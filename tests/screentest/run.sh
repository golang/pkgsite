#!/usr/bin/env bash

# Copyright 2021 The Go Authors. All rights reserved.
# Use of this source code is governed by a BSD-style
# license that can be found in the LICENSE file.

set -e

source devtools/lib.sh || { echo "Are you at repo root?"; exit 1; }
source devtools/docker.sh || { echo "Are you at repo root?"; exit 1; }


# Do not truncate commands when displaying them (see runcmd in devtools/lib.sh).
MAXWIDTH=0

# Use the commit containing per-test retrypixels.
# TODO: Change back to latest when this commit is under a tag
# in x/website.
screentest_version=1137bfaf

# This should match the version we are using in devtools/docker/compose.yaml.
chromedp_version=131.0.6778.33

chromedp_port=9222
frontend_port=8080
postgres_port=5432

usage() {
  >&2 cat <<EOUSAGE
Usage: $0 [OPTIONS] [ci|local|exp|dev|staging|prod]

  [ci]
    Run tests against a local server with a seeded database. This is what runs on
    LUCI in post-submit and should always pass on master.

  [local]
    Run ci tests without using 'docker compose'.
    Docker is used to run Postgres and headless Chrome, but the frontend and screentest
    binaries are run outside of docker. The database is created and seeded if necessary,
    but not brought down, so subsequent runs can reuse its state. Headless Chrome is
    also left running, because it takes a while to bring it down. Use 'docker container list'
    followed by 'docker container stop' to stop these docker containers.
    This is a good choice for testing locally before mailing a CL.

  [exp|dev|staging|prod]
    Run the tests against live instance of the given env. Use to verify that there
    are no unexpected changes after a deploy is complete.

Options:

  -concurrency <N>
    Set the number of testcases to run concurrently. Defaults to 1. Setting this too
    high in lower memory environments may cause instability in tests.

  -idtoken <TOKEN>
    Provide an identity token to pass to servers that require one.
    Generate a token with 'gcloud auth print-identity-token'.

  -rm
    Remove containers and volumes after tests are finished.
    You can provide this with no command-line argument to remove resources from a previous
    command that did not specify -rm.

  -run <REGEXP>
    Run only tests whose names match REGEXP.

  -update
    Recapture every snapshot during this test run.


EOUSAGE
  exit 1
}

dcompose() {
  msg="$@"
  # Scrub auth headers from output.
  local hdr_prefix="-headers '"
  local squote="'"
  if [[ $msg == *"$hdr_prefix"* ]]; then
    local before="${msg%%"$hdr_prefix"*}"
    local after="${msg#*"$hdr_prefix"}"
    after="${after#*"$squote"}"
    msg="${before}${hdr_prefix}<redacted>${squote}${after}"
  fi
  local cmd="docker compose -f devtools/docker/compose.yaml"
  info "\$ $cmd $msg"
  $cmd "$@"
}

rm=false
env=

cleanup() {
  if [[ $env != local ]]; then
    dcompose stop
    if $rm; then
      dcompose down --volumes --remove-orphans
    fi
  fi
  if [ ! -z $frontend_pid ]; then
    # The pid we captured is that of the 'go run' command; we want to kill its child.
    runcmd pkill --parent $frontend_pid
  fi
}

main() {
  trap cleanup EXIT
  local concurrency idtoken update run
  while [[ $1 = -* ]]; do
    case "$1" in
      -concurrency)
        shift
        concurrency="-c $1"
        ;;
     -idtoken)
        shift
        idtoken=$1
        ;;
     -update)
        update="-update"
        ;;
     -rm)
        rm=true
        ;;
     -run)
        shift
        run="-run '$1'"
        ;;
      *)
        usage
        exit 1
    esac
    shift
  done

  # -rm by itself brings down previous containers (see cleanup).
  if [[ $1 = '' && $rm ]]; then
    exit 0
  fi

  env=$1
  # The loop above stops at the first argument that does not begin with '-', so
  # anything after the environment was never parsed.
  if [[ $# -gt 1 ]]; then
    die "flags must come before the environment; unparsed arguments after '$env': ${*:2}"
  fi

  local debugger_url="-d ws://localhost:$chromedp_port"
  local test_server headers
  case $env in
    ci)
      test_server="http://frontend:$frontend_port"
      debugger_url="-d ws://chromedp:$chromedp_port"
      ;;
    exp|dev|staging)
      test_server="https://$env-pkg.go.dev"
      debugger_url="-d ws://chromedp:$chromedp_port"
      local hdrs="Authorization: Bearer $idtoken"
      if [[ -n "$GO_DISCOVERY_E2E_QUOTA_BYPASS" ]]; then
        hdrs="X-Go-Discovery-Auth-Bypass-Quota:$GO_DISCOVERY_E2E_QUOTA_BYPASS,X-Go-Discovery-Auth-Bypass-Cache:$GO_DISCOVERY_E2E_QUOTA_BYPASS,$hdrs"
      else
        warn "GO_DISCOVERY_E2E_QUOTA_BYPASS is not set; cache and quota will not be bypassed"
      fi
      headers="-headers '$hdrs'"
      ;;
    prod)
      test_server="https://pkg.go.dev"
      if [[ -n "$GO_DISCOVERY_E2E_QUOTA_BYPASS" ]]; then
        headers="-headers 'X-Go-Discovery-Auth-Bypass-Quota:$GO_DISCOVERY_E2E_QUOTA_BYPASS,X-Go-Discovery-Auth-Bypass-Cache:$GO_DISCOVERY_E2E_QUOTA_BYPASS'"
      else
        warn "GO_DISCOVERY_E2E_QUOTA_BYPASS is not set; cache and quota will not be bypassed"
      fi
      ;;
    local)
      test_server="http://localhost:$frontend_port"
      ;;
    *)
      usage
      ;;
  esac

  local testfiles=tests/screentest/testcases.txt
  if [[ "$env" == ci || "$env" == local ]]; then
    testfiles=tests/screentest/testcases.*
  fi
  # TODO: Remove -retrypixels once cmd/screentest in golang.org/x/website supports
  # retrying failed testcases unconditionally without a pixel difference threshold.
  # A high threshold is currently required so screentest's 3-attempt retry loop is
  # not aborted prematurely when transient rendering glitches exceed 20px.
  local cmd="screentest -o tests/screentest/output -retrypixels 2000000 $concurrency $debugger_url $headers $update $run $test_server tests/screentest/testdata $testfiles"

  # Pre-create output directory on the host so it is owned by the host runner user
  # and has open permissions for docker to write to.
  mkdir -p tests/screentest/output
  chmod 777 tests/screentest/output

  if [[ "$env" = ci ]]; then
    export GO_DISCOVERY_CONFIG_DYNAMIC="tests/screentest/config.yaml"
    export GO_DISCOVERY_DATABASE_NAME="discovery_e2e_test"
    export GO_DISCOVERY_SEED_DB_FILE="tests/screentest/seed.txt"
    export GO_DISCOVERY_VULN_DB="file:///pkgsite/tests/screentest/testdata/vulndb-v1"
    dcompose run --rm seeddb
    dcompose up --detach chromedp
    dcompose up --detach --force-recreate frontend
    dcompose run --rm --entrypoint bash go -c "
      GODEBUG=cmdgonetlimit=3 go install golang.org/x/website/cmd/screentest@$screentest_version
      go run ./devtools/cmd/wait_available --timeout 120s frontend:$frontend_port -- \
      $(echo $cmd) || { chmod -R 777 tests/screentest/output; exit 1; }"
  elif [[ "$env" == local ]]; then
    run_locally "$cmd"
  else
    dcompose up --detach chromedp
    dcompose run --rm --entrypoint bash go -c "
      go install golang.org/x/website/cmd/screentest@$screentest_version
      $(echo $cmd) || { chmod -R 777 tests/screentest/output; exit 1; }"
  fi
}


# run_locally: run outside of the docker compose network, but use
# docker for each component.
run_locally() {
  local cmd="$1"

  if ! command -v screentest &> /dev/null; then
    runcmd go install golang.org/x/website/cmd/screentest@$screentest_version
  else
    info using locally installed screentest
  fi

  export GO_DISCOVERY_DATABASE_NAME=discovery-db
  export GO_DISCOVERY_DATABASE_HOST=localhost
  export GO_DISCOVERY_DATABASE_PORT=$postgres_port
  export GO_DISCOVERY_DATABASE_USER=postgres
  export GO_DISCOVERY_DATABASE_PASSWORD=postgres
  export GO_DISCOVERY_LOG_LEVEL=warning
  export GO_DISCOVERY_VULN_DB=file:///$PWD/tests/screentest/testdata/vulndb-v1
  # Temporary promotional banners (such as the Go Developer Survey banner) are
  # date-dependent; keep them out of the screenshots that are compared against
  # stored goldens.
  export GO_DISCOVERY_DISABLE_TEMPORARY_BANNER=true

  if ! listening $postgres_port; then
    info setting up postgres DB
    runcmd docker run --detach \
      -e POSTGRES_DB=$GO_DISCOVERY_DATABASE_NAME \
      -e POSTGRES_USER=$GO_DISCOVERY_DATABASE_USER \
      -e POSTGRES_PASSWORD=$GO_DISCOVERY_DATABASE_PASSWORD \
      -e LANG=C \
      -p $postgres_port:$postgres_port \
      --rm \
      docker.io/pgvector/pgvector:pg14
    wait_for $postgres_port
    # Postgres can take some time to start up even after it is listening to the port.
    runcmd sleep 4
    runcmd go run ./devtools/cmd/db create
    runcmd go run ./devtools/cmd/db migrate
  fi

  info seeding DB
  go run ./devtools/cmd/seeddb -seed tests/screentest/seed.txt

  if ! listening $frontend_port; then
    info starting frontend

    go run ./cmd/frontend -host localhost:$frontend_port &
    wait_for $frontend_port
    frontend_pid=$!
  fi
  if ! listening $chromedp_port; then
    info starting chromedp
    runcmd docker run --detach --rm --network host --shm-size 8G \
          --name headless-shell \
          docker.io/chromedp/headless-shell:$chromedp_version --remote-debugging-port $chromedp_port
    wait_for $chromedp_port
    # Give some extra time after listening.
    runcmd sleep 2
  elif pgrep -u $USER headless-shell > /dev/null; then
    err "running headless-shell locally will give different results"
  fi

  info "running screentest"
  runcmd eval $cmd
}

listening() {
	nc -z localhost $1
}

wait_for() {
	timeout 5s bash -c -- "while ! nc -z localhost $1; do sleep 1; done"
}

main "$@"
