// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// These tests are an entry point to our CI code.
// We want LUCI builders that run "go test ./..." to execute our scripts.
//
// [TestLint] needs nothing but a Go toolchain, so it runs on every Linux
// builder. [TestIntegration] stands up our services in containers, so it runs
// only on Go builders with Docker, with PKGSITE_CI_MODE selecting which of its
// stages to run.

package pkgsite

import (
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/pkgsite/internal/testenv"
)

// modeEnv names the environment variable that selects which [TestIntegration]
// stages to run. On a Go builder with Docker an unset value means modeCore,
// while the "screentest" run mod sets it to modeScreentest.
const modeEnv = "PKGSITE_CI_MODE"

const (
	// modeCore runs the deterministic stages: the NPM lint and tests, all.bash
	// ci (the PostgreSQL-backed test suite), and the search integration tests.
	modeCore = "core"

	// modeScreentest runs only the headless-Chrome visual regression suite,
	// which is prone to rendering and timing flakes.
	modeScreentest = "screentest"
)

// TestLint runs the checks that need nothing but a Go toolchain, so that they
// run on every Linux builder rather than only the few that have Docker.
func TestLint(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("skipping on non-Linux machines")
	}
	if os.Getenv("GO_DISCOVERY_TESTDB") != "" {
		t.Skip("skipping inside all.bash ci container")
	}
	runStage(t, "AllBash", "./all.bash", "lint")
}

// TestIntegration runs the CI stages that stand up our services in containers:
// PostgreSQL for the database tests, headless Chrome for the screenshot tests
// and Node for the JavaScript ones.
//
// It runs on Go builders that have Docker. Elsewhere, including on a developer
// machine running "go test ./...", it skips unless PKGSITE_CI_MODE opts in.
func TestIntegration(t *testing.T) {
	mode := os.Getenv(modeEnv)
	switch mode {
	case "":
		builder := os.Getenv("GO_BUILDER_NAME")
		if builder == "" {
			t.Skipf("neither %s nor GO_BUILDER_NAME is set", modeEnv)
		}
		// TODO(matloob): remove the check for the docker builder name once the docker
		// builders are turned down.
		if !strings.Contains(builder, "docker") {
			testenv.MustHaveExternalNetwork(t)
		}
		mode = modeCore
	case modeCore, modeScreentest:
		// Valid modes.
	default:
		t.Fatalf("unknown %s=%q, want %q or %q", modeEnv, mode, modeCore, modeScreentest)
	}
	_, errDocker := exec.LookPath("docker")
	_, errPodman := exec.LookPath("podman")
	if errDocker != nil && errPodman != nil {
		// TODO(matloob): remove the check for the docker builder name once the docker
		// builders are turned down.
		if os.Getenv(modeEnv) != "" || strings.Contains(os.Getenv("GO_BUILDER_NAME"), "docker") {
			t.Fatalf("neither docker nor podman is installed: %v, %v", errDocker, errPodman)
		}
		t.Skipf("neither docker nor podman is installed: %v, %v", errDocker, errPodman)
	}
	dockerCmd := "docker"
	if errDocker != nil {
		dockerCmd = "podman"
	}

	// Tear the compose project down on the way in as well as the way out. A
	// build that is killed part way through leaves containers behind holding
	// the database port, which would otherwise fail every later build that
	// lands on the same reused builder.
	composeDown(t)
	t.Cleanup(func() {
		chownRepo(t)
		composeDown(t)
	})

	if mode == modeScreentest {
		t.Run("Screentest", func(t *testing.T) {
			t.Cleanup(func() {
				if !t.Failed() {
					return
				}
				const outDir = "tests/screentest/output"
				if _, err := os.Stat(outDir); err != nil {
					t.Logf("stat screentest output: %v", err)
					return
				}
				if err := os.CopyFS(t.ArtifactDir(), os.DirFS(outDir)); err != nil {
					t.Logf("copy screentest output: %v", err)
				}
				// LUCI Milo's interactive image diff viewer renders automatically
				// when a test result has artifacts named actual_image, expected_image,
				// and image_diff. Find the first failing diff and copy its images to the root
				// of t.ArtifactDir() with those names.
				_ = filepath.WalkDir(outDir, func(p string, d fs.DirEntry, err error) error {
					b, ok := strings.CutSuffix(p, ".diff.png")
					if err != nil || !ok || d.IsDir() {
						return nil
					}
					artDir := t.ArtifactDir()
					if copyFile(filepath.Join(artDir, "actual_image"), b+".got.png") == nil &&
						copyFile(filepath.Join(artDir, "expected_image"), b+".want.png") == nil &&
						copyFile(filepath.Join(artDir, "image_diff"), p) == nil {
						return filepath.SkipAll
					}
					return nil
				})
			})
			runCmd(t, "./tests/screentest/run.sh", "-rm", "-concurrency", "1", "ci")
		})
		return
	}

	t.Run("NPM", func(t *testing.T) {
		t.Parallel()

		if !runStage(t, "Install", "./devtools/nodejs.sh", "npm", "ci") {
			return
		}
		runStage(t, "Lint", "./devtools/nodejs.sh", "npm", "run", "lint")
		runStage(t, "Test", "./devtools/nodejs.sh", "npm", "run", "test")
	})
	t.Run("Services", func(t *testing.T) {
		t.Parallel()

		if os.Getenv("GO_BUILDER_NAME") != "" {
			// On ephemeral builders, run Go tests directly on the host using the
			// host Go toolchain and caches against tmpfs PostgreSQL.
			t.Run("AllBash", func(t *testing.T) {
				dbEnv := startPostgres(t, dockerCmd)
				// Clear GO_BUILDER_NAME and PKGSITE_CI_MODE so "go test ./..." inside
				// all.bash skips TestIntegration instead of recursing.
				allBashEnv := append(dbEnv, "GO_BUILDER_NAME=", modeEnv+"=")
				runCmdEnv(t, allBashEnv, "./all.bash", "test")
			})
			t.Run("SearchTest", func(t *testing.T) {
				runSearchTest(t, dockerCmd)
			})
		} else {
			runStage(t, "AllBash", "./devtools/docker/compose.sh", "run", "--rm", "allbash", "test")
			runStage(t, "SearchTest", "./tests/search/run.sh")
		}
	})
}

// startPostgres starts an ephemeral tmpfs-backed PostgreSQL container with
// fsync disabled and returns environment variables pointing at it.
func startPostgres(t *testing.T, dockerCmd string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), dockerCmd, "run", "--detach",
		"--tmpfs", "/var/lib/postgresql/data",
		"-e", "LANG=C",
		"-e", "POSTGRES_DB=discovery-db",
		"-e", "POSTGRES_USER=postgres",
		"-e", "POSTGRES_PASSWORD=postgres",
		"-p", "127.0.0.1::5432",
		"docker.io/pgvector/pgvector:pg14",
		"postgres", "-c", "fsync=off", "-c", "synchronous_commit=off", "-c", "full_page_writes=off", "-c", "max_connections=200",
	)
	cmd.Stderr = t.Output()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("starting postgres container: %v", err)
	}
	cid := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), composeDownTimeout)
		defer cancel()
		if out, err := exec.CommandContext(ctx, dockerCmd, "rm", "-f", cid).CombinedOutput(); err != nil {
			t.Logf("removing postgres container %s: %v\n%s", cid, err, out)
		}
	})

	portCmd := exec.CommandContext(t.Context(), dockerCmd, "port", cid, "5432/tcp")
	portCmd.Stderr = t.Output()
	portOut, err := portCmd.Output()
	if err != nil {
		t.Fatalf("querying postgres port: %v", err)
	}
	firstLine, _, _ := strings.Cut(strings.TrimSpace(string(portOut)), "\n")
	_, port, err := net.SplitHostPort(strings.TrimSpace(firstLine))
	if err != nil {
		t.Fatalf("parsing postgres port %q: %v", firstLine, err)
	}

	deadline := time.Now().Add(60 * time.Second)
	for {
		if exec.CommandContext(t.Context(), dockerCmd, "exec", cid, "pg_isready", "-h", "127.0.0.1", "-U", "postgres").Run() == nil {
			if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second); err == nil {
				conn.Close()
				break
			}
		}
		if time.Now().After(deadline) || t.Context().Err() != nil {
			logCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			logs, _ := exec.CommandContext(logCtx, dockerCmd, "logs", cid).CombinedOutput()
			cancel()
			if err := t.Context().Err(); err != nil {
				t.Fatalf("waiting for postgres container: %v\n%s", err, logs)
			}
			t.Fatalf("postgres container did not become ready within 60s:\n%s", logs)
		}
		time.Sleep(250 * time.Millisecond)
	}

	return []string{
		"GO_DISCOVERY_DATABASE_HOST=127.0.0.1",
		"GO_DISCOVERY_DATABASE_PORT=" + port,
		"GO_DISCOVERY_DATABASE_USER=postgres",
		"GO_DISCOVERY_DATABASE_PASSWORD=postgres",
		"GO_DISCOVERY_DATABASE_NAME=discovery-db",
		"GO_DISCOVERY_LOG_LEVEL=info",
		"GO_DISCOVERY_SERVE_STATS=true",
	}
}

// runSearchTest runs the search integration tests directly on the host against
// an ephemeral tmpfs PostgreSQL container, mirroring tests/search/run.sh without
// multi-container compose networking.
func runSearchTest(t *testing.T, dockerCmd string) {
	dbEnv := startPostgres(t, dockerCmd)
	env := slices.Concat(dbEnv, []string{
		"GO_DISCOVERY_DATABASE_NAME=discovery_symbol_test",
		"GO_DISCOVERY_CONFIG_DYNAMIC=tests/search/config.yaml",
		"GO_DISCOVERY_DISABLE_TEMPORARY_BANNER=true",
		"GO_DISCOVERY_CONFIG_BUCKET=",
		"GO_DISCOVERY_REDIS_HOST=",
		"PORT=",
	})

	runCmdEnv(t, env, "go", "run", "./devtools/cmd/db", "create")
	runCmdEnv(t, env, "go", "run", "./devtools/cmd/db", "migrate")
	runCmdEnv(t, env, "go", "run", "./devtools/cmd/seeddb", "-seed", "tests/search/seed.txt")

	frontendBin := filepath.Join(t.TempDir(), "frontend")
	runCmd(t, "go", "build", "-o", frontendBin, "./cmd/frontend")
	addr := startFrontend(t, frontendBin, env)

	runCmdEnv(t, env, "go", "run", "./tests/search", "-frontend", "http://"+addr)
}

// startFrontend starts the compiled frontend binary on a localhost ephemeral
// port, waits until it accepts TCP connections, and kills it on test cleanup.
func startFrontend(t *testing.T, bin string, extraEnv []string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("picking frontend port: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, bin, "-host="+addr)
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.Stdout = t.Output()
	cmd.Stderr = t.Output()
	t.Logf("$ %s -host=%s", bin, addr)
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("starting frontend: %v", err)
	}

	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitCtx, waitCancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer waitCancel()
	for {
		if conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(waitCtx, "tcp", addr); err == nil {
			conn.Close()
			return addr
		}
		select {
		case <-done:
			t.Fatalf("frontend exited before becoming ready: %v", waitErr)
		case <-waitCtx.Done():
			if err := t.Context().Err(); err != nil {
				t.Fatalf("waiting for frontend: %v", err)
			}
			t.Fatalf("frontend did not become ready at %s within 60s", addr)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// composeDownTimeout bounds teardown, which must not hang a build.
const composeDownTimeout = 5 * time.Minute

// composeDown removes the containers, volumes and networks of the compose
// project used by the CI stages.
func composeDown(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), composeDownTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "./devtools/docker/compose.sh",
		"down", "--volumes", "--remove-orphans")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("compose down failed; containers may be left behind for the next build on this machine: %v\n%s", err, out)
	}
}

// chownRepo resets ownership of files created by root inside Docker containers
// (such as node_modules) back to the host user so Swarming can delete the workdir.
func chownRepo(t *testing.T) {
	if runtime.GOOS != "linux" {
		return
	}
	if _, err := exec.LookPath("docker"); err != nil {
		// If we're running on rootless podman, we're not running as root
		// so the files already are not owned by root.
		return
	}
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), composeDownTimeout)
	defer cancel()

	ug := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	cmd := exec.CommandContext(ctx, "./devtools/nodejs.sh", "chown", "-R", ug, "/pkgsite")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Logf("chown failed: %v\n%s", err, out)
	}
}

// runStage runs a CI stage as a subtest, streaming its output into the test
// log, and reports whether the subtest passed.
func runStage(t *testing.T, stage, name string, args ...string) bool {
	t.Helper()
	return t.Run(stage, func(t *testing.T) {
		t.Helper()
		runCmd(t, name, args...)
	})
}

// runCmd streams a command's output into the test log. t.Output is line
// buffered, so that the output of a stage is attributed to the test and appears
// as it is produced rather than only once the stage finishes.
func runCmd(t *testing.T, name string, args ...string) {
	t.Helper()
	runCmdEnv(t, nil, name, args...)
}

func runCmdEnv(t *testing.T, extraEnv []string, name string, args ...string) {
	t.Helper()
	t.Logf("$ %s %s", name, strings.Join(args, " "))

	cmd := exec.CommandContext(t.Context(), name, args...)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.Stdout = t.Output()
	cmd.Stderr = t.Output()
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func copyFile(dst, src string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0644)
}
