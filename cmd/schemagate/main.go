// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

// Command schemagate holds the published schemas to their compatibility rule
// on main and on each release branch.
//
// Within one API version a schema changes only additively: a description may
// change and an optional property may be added where the object accepted no
// extra property under its name, or where the repository's compat-exceptions.json
// says why no document can have used it. Removing or renaming a property, making
// one required, and narrowing what a value may be each need a new API version.
//
//	schemagate compat [-repo DIR] [-baseline REV] [-staged] [-exceptions FILE]
//
// compares every schema in json/ with the same schema at the newest release tag
// carrying that API version, and refuses a removed or renamed property, a
// property added to required, a narrowed type, a removed enum member, an added
// or changed const or pattern, a tightened minimum, maximum or
// additionalProperties, a boolean subschema changed to false or from true, a
// removed $defs entry, and any other change it does not classify as additive.
// It passes a changed description, an optional property added where the object
// accepted no extra property under that name, and a change that accepts more:
// an enum member added, a type widened, an entry dropped from required, a type,
// enum, const, pattern, minimum or maximum dropped, a minimum or maximum
// loosened, a boolean subschema changed from false or to true. It does so only
// in a positive position. In a negative position accepting more can make the
// schema accept less: under not, if or contains, in a branch of a oneOf whose
// branches can match the same value, or in a subschema a $ref from such a place
// reaches, from the same schema file or another compared one. There every
// change to one of those keywords, and every added property, is refused as
// unclassified. No value can match two branches of a oneOf when they accept
// different types, or different const or enum values, or when one of two
// branches accepts only objects and one requires a property the other cannot
// carry, or both require one whose const or enum values differ.
// It refuses an optional property added where the object accepted one before —
// its additionalProperties absent, true or a schema, or the name matching one of
// its patternProperties — because a document written before may already carry
// that name with a value the new property refuses.
//
// A subschema that carries only a $ref to a place in its own file, and
// annotations, is compared as the subschema it leads to, so an inline subschema
// replaced by a $ref to an equal $defs entry, or a $ref moved to another equal
// entry, passes, and a change in the entry is refused at the entry's pointer in
// the updated file. A pair spelled alike is compared where it leads, in each
// file, rather than followed from here, and a definition that reaches itself is
// compared once. A $ref into another file, or to a place its file lacks, is
// judged as a keyword: a $ref changed from one target to another is refused as
// unclassified.
//
// A schema whose API version no release carries yet is compared with nothing and
// passes, saying so; a repository with no release tag at all is not judged.
//
// compat-exceptions.json, at the root of the judged schemas (read from the index
// under -staged, from the working tree otherwise, or from the file -exceptions
// names), admits such an addition:
//
//	{"exceptions": [{"schema": "component-v1beta1.schema.json",
//	  "pointer": "#/properties/spec/properties/labels", "property": "example",
//	  "reason": "Why no document written before can have used this name with another kind of value."}]}
//
// Each entry names the schema file in json/ by its file name, the JSON pointer
// of the object and the property as the refusal prints them, and a reason that
// is not blank. An entry that matches no refusal is refused itself when the
// judged schema does not declare that property at that pointer, or when the
// baseline has a node there that does not declare it. It is kept when the
// baseline already declares the property there, as once a release carries the
// admission, or lacks that object or schema file, as for one added after the
// first release of its API version: a comparison with an earlier release still
// needs it. An absent file admits nothing; an unreadable or malformed one leaves
// nothing judged.
//
// Exit status: 0 passed, 1 refused, 2 nothing was judged (a usage error, an
// unreadable repository, a shallow clone, a repository with no release tag, an
// exceptions file that cannot be read or is malformed).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

const usage = `usage:
  schemagate compat [-repo DIR] [-baseline REV] [-staged] [-exceptions FILE]

compat  compares the schemas with the last release carrying their API version and
        refuses a change it does not accept within one API version.

Run "schemagate compat -h" for the command's flags.
Exit status: 0 passed, 1 refused, 2 nothing was judged.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var (
		refused bool
		err     error
	)
	switch args[0] {
	case "compat":
		fs := flag.NewFlagSet("schemagate compat", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var opts compatOptions
		fs.StringVar(&opts.repo, "repo", ".", "the schemas repository")
		fs.StringVar(&opts.baseline, "baseline", "", "compare with this revision instead of the newest release carrying each API version")
		fs.BoolVar(&opts.staged, "staged", false, "check the schemas and compat-exceptions.json in the index, and only when it changes one of them")
		fs.StringVar(&opts.exceptions, "exceptions", "", "read the exceptions from this file instead of compat-exceptions.json at the root of the judged schemas")
		if err := fs.Parse(args[1:]); err != nil {
			return parseStatus(err)
		}
		if fs.NArg() != 0 {
			fmt.Fprintf(stderr, "schemagate compat: unexpected argument %q\n", fs.Arg(0))
			return 2
		}
		refused, err = runCompat(opts, stdout)
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "schemagate: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "schemagate %s: nothing was judged: %v\n", args[0], err)
		return 2
	}
	if refused {
		return 1
	}
	return 0
}

// parseStatus is the exit status for a flag-parsing error: asking for the flags
// with -h is not a failure.
func parseStatus(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}
