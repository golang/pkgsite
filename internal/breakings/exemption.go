// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// This file deals with exemptions from compatibility guarantees that are expressed
// in comments.
//
// TODO(jba): handle exemptions of embedded fields. Currently, if the embedded
// struct or the embedded field line on the outer struct has an exempting
// doc, we will observe it as a field of the outer struct and won't see the
// doc.

package breakings

import (
	"fmt"
	"regexp"
	"strings"
)

// exemptionRegexps holds compiled regular expressions that match comment text
// indicating that a symbol or package should be exempted from compatibility.
// These were discovered by using AI to analyze a corpus of modules.
//
// Note that cleanDoc replaces newlines inside a single comment group with
// spaces (turning a blank comment line into two spaces), so patterns should
// not rely solely on '\n' to detect sentence or paragraph boundaries.
var exemptionRegexps = compileExemptionRegexps()

func compileExemptionRegexps() []*regexp.Regexp {
	patterns := []string{
		// Compatibility / stability / semver disclaimers.
		`\b(no|not|excluded|exempt|without)\b[^.\n]{0,60}\b(compatibility|stability|semver|semantic\s+version(ing)?)\s+((guarantee|promise|requirement)s?|polic(y|ies))\b`,
		`\bnot\s+covered\s+by\b[^.\n]{0,40}\bsemantic\s+version(ing)?\s+compatibility\b`,
		`\bnot\s+(be\s+)?considered\s+(a\s+)?breaking\s+changes?\b`,

		// Implementation detail / non-public / internal-use disclaimers.
		`\b(is|are)\s+(an?\s+)?implementation\s+details?\b`,
		`\bnot\s+(a\s+public\s+(type|api|package|interface|function|method|symbol)\b|part\s+of\s+(the\s+)?((public|external)\s+api|contract)\b|an\s+api(?:\s*[.,;!\n]|\s+and\b|\s*$))`,
		`\bnot\s+(intended|meant)\s+for\s+((external|public|direct|general|production)\s+(use|usage|consumption)|users\s+to\s+directly\s+(use|call|import|interact\s+with))\b`,
		`\b(intended|meant|exposed|only)\s+for\s+(?:[^\s.\n]+\s+){0,2}(?:[^\s.\n]*-)?internal\s+(use|usage|tests?|testing)\b`,
		`\bfor\s+(?:[^\s.\n]+\s+){0,2}(?:[^\s.\n]*-)?internal\s+(use|usage|tests?|testing)\s+(only|by|in)\b`,
		`\binternal\s+(use|usage)\s+only\b`,
		`\bonly\s+(used|available)\s+internally\b`,
		`\b(apis?|type|package|function|method|const|var|field|struct|interface)\s+(is|are)\s+used\s+internally\s+(only|by)\b`,
		`\bconsidered\s+an?\s+internal\s+(package|api|type)\b`,
		`\b(package\s+\w+|this(\s+\w+)?|library)\s+is\s+internal(\s+to\b|[,;.!\n]| {2,}|$)`,
		`\busers\s+internal\s+to\b`,
		`\bcontains\s+internal\s+helper\s+functions\b`,

		// Disclaimers against direct use, calling, or importing.
		`\b((do|must|should(\s+generally)?|is|are)\s+not|not\s+(intended|meant|expected|recommended|safe|designed)|never)\s+(?:(be|ever|yet|generally|usually|intended|meant|supposed|expected|designed|safe|recommended|to)\s+){0,4}(use|used|call|called|import|imported|reference\s+this\s+package)\b[^.\n]{0,20}\bdirectly\b`,
		`\bshould\s+only\b[^.\n]{0,30}\bbe\s+(imported|used|called)\s+by\b`,

		// Unstable / not-stable disclaimers.
		`\b(is|are|considered|marked)\s+(currently\s+)?(an?\s+)?unstable\b`,
		`\bunstable\s+(api|package|interface|type)\b`,
		`\b(this|it|package|apis?|interface|method|func(tion)?|type|field|format|therein)\b[^.\n]{0,20}\b(is|are|should)\s+not\s+(yet\s+|currently\s+|be\s+)?(considered\s+|guaranteed\s+to\s+be\s+)?(a\s+)?stable\b`,
		`\bnot\s+(yet|considered|guaranteed\s+to\s+be)\s+stable\b`,

		// Experimental / alpha / preview / subject-to-change disclaimers.
		`(?:^|\n\s*|\.\s+| {2,})\w+\s+is\s+(currently\s+)?(considered\s+|an?\s+)?experimental\b`,
		`\b(all\s+apis?|everything(\s+here)?|package\s+\w+|this\s+(package|api|interface|type|method|func(tion)?|field|implementation|plugin|setting|functionality|app(\s+module)?)|the\s+(interface|implementation|apis?|package|(\w+\s+)?module)|it)\b[^.\n]{0,30}\b(is|are)\s+(currently\s+)?(considered\s+|an?\s+|a\s+collection\s+of\s+)?experimental\b`,
		`\bthis\s+is\s+(currently\s+)?(an?\s+|the\s+)?experimental\b`,
		`\b(is|are)\s+under\s+experiments?\b`,
		`\bpackage\s+\w+\s+(contains|provides|is)\s+(a\s+collection\s+of\s+)?experimental\b`,
		`\bexperimental\s+(notice|preview|state|api)\b`,
		`(?:^|[.\n]\s*| {2,})experimental\s*[:.]\s*(this\s+(api|function|method|type|field|package)|as\s+with|subject\s+to\s+change|[^\n.]*\b(preview|subject\s+to\s+(potential\s+)?breaking\s+change))`,
		`(?:^|\n\s*|\.\s+| {2,})experimental\.(?:\s|$)`,
		`(?:^|[.\n]\s*| {2,}|⚠️\s*)experimental\s+(feature;\s*|and\s+)?(subject\s+to\s+change|may\s+(be\s+)?changed?|has\s+no\s+compatibility)\b`,
		`\b(is|as)\s+an?\s+(alpha|preview|beta|prototype)\s+(api|package|implementation)\b`,
		`\bthis\s+(api|package|interface|type|method|function)\s+is\s+(in\s+)?(alpha|beta|preview|a\s+work[\s-]in[\s-]progress)\b`,
		`\b(api|interface|package|naming|method|function|type|field|all\s+features(\s+here)?)\b[^.\n]{0,40}\b(subject\s+to\s+(breaking\s+)?change|may\s+change\s+without(\s+advance|\s+prior)?\s+notice|(can|may)\s+(be\s+)?(changed?|removed|deleted)(\s+or\s+(changed?|removed|deleted))?\s+at\s+any\s+time)\b`,
		`\bapi\s+surface\s+(can|may|might)\s+(change|be\s+changed)\b`,
		`\bsoft[\s-]release\b`,

		// Testing-only disclaimers.
		`\bonly\s+(intended\s+|meant\s+|used\s+)?for\s+testing\b`,
		`\bfor\s+testing(\s+purposes|\s+and\s+(analysis|debugging))?\s+only\b`,
	}
	res := make([]*regexp.Regexp, 0, len(patterns))
	for _, s := range patterns {
		res = append(res, regexp.MustCompile(`(?i)`+s))
	}
	return res
}

// mayAddMethodsRegexp matches documentation that reserves the right to add
// methods to an interface, as in "Methods may be added to this interface."
// Unlike exemptionRegexps, it does not exempt the type as a whole: only
// methods added to it are exempt, not methods removed or changed. See
// [API.addedMethodExemptReason].
var mayAddMethodsRegexp = regexp.MustCompile(`(?i)\bmethods\s+may\s+be\s+added\s+to\s+this\s+interface\b`)

// exemptDoc determines whether doc, a documentation string, suggests that a symbol or
// package is exempt from compatibility.
// It returns the matching regexp and matched substring, or ("", "") if none match.
func exemptDoc(doc string) (re, match string) {
	if doc == "" {
		return "", ""
	}
	for _, r := range exemptionRegexps {
		if loc := r.FindStringIndex(doc); loc != nil {
			return r.String(), doc[loc[0]:loc[1]]
		}
	}
	return "", ""
}

// exemptReason returns a human-readable reason if doc matches an exemption
// regexp, or "" otherwise.
func exemptReason(doc string) string {
	if re, match := exemptDoc(doc); re != "" {
		return fmt.Sprintf("regexp %q matched %q", re, match)
	}
	return ""
}

// isXXXName reports whether an unqualified symbol or member name starts with
// "XXX_", indicating a protobuf internal symbol that is exempt.
func isXXXName(name string) bool {
	return strings.HasPrefix(name, "XXX_")
}

// symbolExemptReason returns the reason a single symbol or member with the given
// unqualified name and doc is exempt, or "" if it is not exempt.
func symbolExemptReason(name, doc string) string {
	if isXXXName(name) {
		return "likely protobuf internal symbol"
	}
	return exemptReason(doc)
}

// isPrivate reports whether "private" is a component of path.
func isPrivate(path string) bool {
	return strings.Contains("/"+path+"/", "/private/")
}

// PackageExemptReason returns the reason the entire package is exempt from
// compatibility guarantees, or "" if it is not exempt.
func (a *API) PackageExemptReason() string {
	if a == nil {
		return ""
	}
	// AWS uses "private". Check here instead of during parsing because we don't want to
	// exclude these packages entirely.
	if isPrivate(a.packagePath) {
		return "'private' in import path"
	}
	return exemptReason(a.packageDoc)
}

// SymbolExemptReason returns the reason that exempts the named symbol or
// member from compatibility guarantees, or "" if it is not exempt.
func (a *API) SymbolExemptReason(name string) string {
	if name == "" {
		return ""
	}
	if a == nil || a.symbols == nil {
		return ""
	}
	top, member, hasMember := strings.Cut(name, ".")
	sym := a.symbols.symbols[top]
	if sym == nil {
		return ""
	}
	if r := symbolExemptReason(top, sym.doc); r != "" {
		return r
	}
	if hasMember && sym.stype != nil {
		return a.memberExemptReason(sym.stype, member)
	}
	return ""
}

// addedMethodExemptReason returns the reason that exempts the named member
// from compatibility guarantees when it does not exist in a, the old API, or
// "" if there is none. That is the case when the member's type documents
// that methods may be added to it (see mayAddMethodsRegexp).
func (a *API) addedMethodExemptReason(name string) string {
	top, _, isMember := strings.Cut(name, ".")
	if !isMember || a.Definition(name) != "" {
		return ""
	}
	if loc := mayAddMethodsRegexp.FindStringIndex(a.Doc(top)); loc != nil {
		return fmt.Sprintf("added method; regexp %q matched %q", mayAddMethodsRegexp, a.Doc(top)[loc[0]:loc[1]])
	}
	return ""
}

// memberExemptReason returns the reason that exempts the member, if any.
// Here "member" means a struct field, interface method, named type method,
// or member of an alias target (RHS). It mirrors memberDoc's traversal.
func (a *API) memberExemptReason(st syntaxType, member string) string {
	switch t := resolveAliases(st, a).(type) {
	case *namedType:
		if t.methods != nil {
			if m := t.methods.symbols[member]; m != nil {
				return symbolExemptReason(member, m.doc)
			}
		}
		if t.underlying != nil {
			return a.memberExemptReason(t.underlying, member)
		}
	case *structType:
		// Every top-level field is a selectable field, so check only the latter.
		if t.selectableFields == nil {
			return ""
		}
		first, rest, ok := strings.Cut(member, ".")
		if f := t.selectableFields.symbols[first]; f != nil {
			if r := symbolExemptReason(first, f.doc); r != "" {
				return r
			}
			if ok {
				return a.memberExemptReason(f.stype, rest)
			}
		}
	case *interfaceType:
		if t.methods != nil {
			if m := t.methods.symbols[member]; m != nil {
				return symbolExemptReason(member, m.doc)
			}
		}
	case *aliasType:
		if t.target != nil {
			u := resolveAliases(t.target, a)
			if name, ok := localDefinedTarget(u, len(t.typeParams)); ok {
				if nt := a.namedTypeFor(name); nt != nil {
					return a.memberExemptReason(nt, member)
				}
			}
			return a.memberExemptReason(u, member)
		}
	}
	return ""
}
