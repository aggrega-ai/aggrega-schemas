// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// baseSchema is a small schema in the shape the published schemas take: a
// closed object with a required property, an enum, a const, a pattern, a bound
// and a $defs entry.
const baseSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "description": "A thing.",
  "additionalProperties": false,
  "required": ["kind"],
  "properties": {
    "kind": {"const": "Thing", "description": "The kind."},
    "mode": {"type": "string", "enum": ["a", "b"]},
    "name": {"type": "string", "pattern": "^[a-z]+$"},
    "size": {"type": "integer", "minimum": 1, "maximum": 10},
    "spec": {"$ref": "#/$defs/Spec"}
  },
  "$defs": {
    "Spec": {"type": "object", "properties": {"x": {"type": "string"}}}
  }
}`

func mustDecode(t *testing.T, s string) any {
	t.Helper()
	v, err := decodeSchema([]byte(s))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return v
}

// TestCompareSchemasRefusesBreakingKinds plants one breaking change per case and
// requires the comparison to name its pointer and its kind.
func TestCompareSchemasRefusesBreakingKinds(t *testing.T) {
	cases := []struct {
		name, from, to, pointer, kind string
	}{
		{"property removed", `"mode": {"type": "string", "enum": ["a", "b"]},`, ``, "#/properties/mode", `property "mode" removed or renamed`},
		{"required added", `"required": ["kind"]`, `"required": ["kind", "name"]`, "#/required", `"name" added to required`},
		{"type narrowed", `"name": {"type": "string",`, `"name": {"type": "null",`, "#/properties/name/type", `type narrowed: "string" no longer accepted`},
		{"enum member removed", `"enum": ["a", "b"]`, `"enum": ["a"]`, "#/properties/mode/enum", `enum member "b" removed`},
		{"const changed", `"const": "Thing"`, `"const": "Other"`, "#/properties/kind/const", `const changed from "Thing" to "Other"`},
		{"pattern changed", `"^[a-z]+$"`, `"^[a-z]{2,}$"`, "#/properties/name/pattern", "pattern changed"},
		{"minimum tightened", `"minimum": 1`, `"minimum": 2`, "#/properties/size/minimum", "minimum tightened from 1 to 2"},
		{"maximum tightened", `"maximum": 10`, `"maximum": 9`, "#/properties/size/maximum", "maximum tightened from 10 to 9"},
		{"additionalProperties tightened", `"properties": {"x": {"type": "string"}}`, `"additionalProperties": false, "properties": {"x": {"type": "string"}}`, "#/$defs/Spec/additionalProperties", "additionalProperties tightened from true to false"},
		{"defs entry removed", `"Spec": {"type": "object", "properties": {"x": {"type": "string"}}}`, `"Other": {"type": "object"}`, "#/$defs/Spec", `$defs entry "Spec" removed`},
		{"unclassified ref change", `"$ref": "#/$defs/Spec"`, `"$ref": "#/$defs/Other"`, "#/properties/spec/$ref", "$ref changed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(baseSchema, tc.from, tc.to, 1)
			if changed == baseSchema {
				t.Fatalf("the plant %q did not apply", tc.from)
			}
			found := compareSchemas("thing-v1beta1.schema.json", mustDecode(t, baseSchema), mustDecode(t, changed))
			for _, f := range found {
				if f.pointer == tc.pointer && strings.Contains(f.kind, tc.kind) {
					return
				}
			}
			t.Fatalf("want a refusal at %s naming %q; got %v", tc.pointer, tc.kind, found)
		})
	}
}

// TestCompareSchemasPassesAdditiveChanges requires the changes the rule allows
// within one API version to produce no finding.
func TestCompareSchemasPassesAdditiveChanges(t *testing.T) {
	cases := []struct{ name, from, to string }{
		{"description changed", `"description": "The kind."`, `"description": "The kind of the thing."`},
		{"optional property added", `"mode": {`, `"note": {"type": "string"}, "mode": {`},
		{"enum member added", `"enum": ["a", "b"]`, `"enum": ["a", "b", "c"]`},
		{"type widened", `"size": {"type": "integer",`, `"size": {"type": "number",`},
		{"required dropped", `"required": ["kind"]`, `"required": []`},
		{"pattern dropped", `, "pattern": "^[a-z]+$"`, ``},
		{"maximum loosened", `"maximum": 10`, `"maximum": 11`},
		{"defs entry added", `"Spec": {`, `"Extra": {"type": "string"}, "Spec": {`},
		{"title added", `"description": "A thing.",`, `"description": "A thing.", "title": "Thing",`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changed := strings.Replace(baseSchema, tc.from, tc.to, 1)
			if changed == baseSchema {
				t.Fatalf("the plant %q did not apply", tc.from)
			}
			if found := compareSchemas("thing-v1beta1.schema.json", mustDecode(t, baseSchema), mustDecode(t, changed)); len(found) != 0 {
				t.Fatalf("want no finding; got %v", found)
			}
		})
	}
}

// TestCompareSchemasBranchesComparedByPosition requires a branch of a oneOf to be
// compared with the same branch, and a change in the branch count to be refused
// as unclassified.
func TestCompareSchemasBranchesComparedByPosition(t *testing.T) {
	old := `{"oneOf": [{"type": "string", "description": "a"}, {"type": "integer"}]}`
	described := `{"oneOf": [{"type": "string", "description": "b"}, {"type": "integer"}]}`
	if found := compareSchemas("s", mustDecode(t, old), mustDecode(t, described)); len(found) != 0 {
		t.Fatalf("a description change inside a branch must pass; got %v", found)
	}
	added := `{"oneOf": [{"type": "string"}, {"type": "integer"}, {"type": "null"}]}`
	found := compareSchemas("s", mustDecode(t, old), mustDecode(t, added))
	if len(found) != 1 || !found[0].unclassified || found[0].pointer != "#/oneOf" {
		t.Fatalf("want one unclassified finding at #/oneOf; got %v", found)
	}
}

// TestApiVersionOf reads the API version from a schema file name.
func TestApiVersionOf(t *testing.T) {
	for name, want := range map[string]string{
		"json/component-v1beta1.schema.json":     "v1beta1",
		"json/wasm-frp-step-v1beta2.schema.json": "v1beta2",
		"json/ir-v1alpha1.schema.json":           "v1alpha1",
		"json/thing-v2.schema.json":              "v2",
	} {
		got, err := apiVersionOf(name)
		if err != nil || got != want {
			t.Errorf("apiVersionOf(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := apiVersionOf("json/unversioned.schema.json"); err == nil {
		t.Errorf("an unversioned file name must be refused")
	}
}

// TestNewestReleaseWith selects the newest release carrying the API version, and
// none when no release carries it.
func TestNewestReleaseWith(t *testing.T) {
	files := map[string][]string{
		"v0.14.0": {"json/a-v1beta2.schema.json"},
		"v0.13.1": {"json/a-v1beta1.schema.json"},
		"v0.13.0": {"json/a-v1beta1.schema.json"},
		"v0.12.0": {"json/a-v1alpha1.schema.json"},
	}
	tags := []string{"v0.14.0", "v0.13.1", "v0.13.0", "v0.12.0"}
	lookup := func(tag string) ([]string, error) { return files[tag], nil }
	for version, want := range map[string]string{"v1beta2": "v0.14.0", "v1beta1": "v0.13.1", "v1alpha1": "v0.12.0", "v1beta3": ""} {
		got, err := newestReleaseWith(tags, version, lookup)
		if err != nil || got != want {
			t.Errorf("newestReleaseWith(%s) = %q, %v; want %q", version, got, err, want)
		}
	}
}

// TestCompareSchemasPropertyAddedToOpenObject adds one optional property, "y",
// to the object at #/properties/spec, whose old shape alone differs per case.
// Where the old object accepted an extra property under that name, a document
// written before may already carry it with another kind of value, so the
// addition is refused, naming the object and the property; where it did not,
// the addition passes.
func TestCompareSchemasPropertyAddedToOpenObject(t *testing.T) {
	const wrapper = `{"type": "object", "additionalProperties": false, "properties": {"spec": %s}}`
	cases := []struct {
		name, old, updated string
		refused            bool
	}{
		{"additionalProperties absent",
			`{"type": "object", "properties": {"x": {"type": "string"}}}`,
			`{"type": "object", "properties": {"x": {"type": "string"}, "y": {"type": "integer"}}}`, true},
		{"additionalProperties true",
			`{"type": "object", "additionalProperties": true, "properties": {"x": {"type": "string"}}}`,
			`{"type": "object", "additionalProperties": true, "properties": {"x": {"type": "string"}, "y": {"type": "integer"}}}`, true},
		{"additionalProperties a schema",
			`{"type": "object", "additionalProperties": {"type": "string"}, "properties": {"x": {"type": "string"}}}`,
			`{"type": "object", "additionalProperties": {"type": "string"}, "properties": {"x": {"type": "string"}, "y": {"type": "integer"}}}`, true},
		{"no properties before",
			`{"type": "object"}`,
			`{"type": "object", "properties": {"y": {"type": "integer"}}}`, true},
		{"name matches an old patternProperties key",
			`{"type": "object", "additionalProperties": false, "patternProperties": {"^[a-z]$": {"type": "string"}}, "properties": {"x": {"type": "string"}}}`,
			`{"type": "object", "additionalProperties": false, "patternProperties": {"^[a-z]$": {"type": "string"}}, "properties": {"x": {"type": "string"}, "y": {"type": "integer"}}}`, true},
		{"additionalProperties false",
			`{"type": "object", "additionalProperties": false, "properties": {"x": {"type": "string"}}}`,
			`{"type": "object", "additionalProperties": false, "properties": {"x": {"type": "string"}, "y": {"type": "integer"}}}`, false},
		{"name matches no old patternProperties key",
			`{"type": "object", "additionalProperties": false, "patternProperties": {"^x-": {"type": "string"}}, "properties": {"x": {"type": "string"}}}`,
			`{"type": "object", "additionalProperties": false, "patternProperties": {"^x-": {"type": "string"}}, "properties": {"x": {"type": "string"}, "y": {"type": "integer"}}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			old := mustDecode(t, fmt.Sprintf(wrapper, tc.old))
			updated := mustDecode(t, fmt.Sprintf(wrapper, tc.updated))
			found := compareSchemas("json/thing-v1beta1.schema.json", old, updated)
			if !tc.refused {
				if len(found) != 0 {
					t.Fatalf("want no finding; got %v", found)
				}
				return
			}
			want := `json/thing-v1beta1.schema.json #/properties/spec: property "y" added where any extra property was accepted before`
			if len(found) != 1 || found[0].String() != want || found[0].added != "y" || found[0].unclassified {
				t.Fatalf("want exactly the finding %q; got %v", want, found)
			}
		})
	}
}

// admitY is an exceptions file admitting the property "y" that openObjectRepo
// adds to the open object #/$defs/Spec.
const admitY = `{"exceptions": [{"schema": "thing-v1beta1.schema.json", "pointer": "#/$defs/Spec", "property": "y", "reason": "No document can carry a Spec yet."}]}`

// addedY is the refusal openObjectRepo's addition draws without an admission.
const addedY = `json/thing-v1beta1.schema.json #/$defs/Spec: property "y" added where any extra property was accepted before`

// openObjectRepo is a released repository whose working tree adds the optional
// property "y" to #/$defs/Spec of thing-v1beta1.schema.json, an object that
// accepted any extra property at the release.
func openObjectRepo(t *testing.T) *gitRepo {
	t.Helper()
	r := newGitRepo(t)
	writeFile(t, r.dir, "json/thing-v1beta1.schema.json", baseSchema)
	r.commit("schema")
	r.git("tag", "v0.1.0")
	changed := strings.Replace(baseSchema, `"properties": {"x": {"type": "string"}}`, `"properties": {"x": {"type": "string"}, "y": {"type": "integer"}}`, 1)
	if changed == baseSchema {
		t.Fatal("the plant did not apply")
	}
	writeFile(t, r.dir, "json/thing-v1beta1.schema.json", changed)
	return r
}

// TestExceptionsFile drives compat through run over a repository adding a
// property to an open object: with no exceptions file it is refused; an entry
// naming it admits it; once a release carries the addition and its entry, the
// entry passes against that release and still admits the addition against the
// first release; an entry for an object or a schema file added after the first
// release passes against both releases; an entry matching no finding is refused
// as stale when its property is declared by neither tree, when it names a schema
// file the judged tree lacks, or when its property was added where the object
// accepted no extra property; a malformed file, or a named file that does not exist,
// leaves nothing judged; -exceptions reads another file; and under -staged the
// file is read from the index, a change to it alone being enough to judge.
func TestExceptionsFile(t *testing.T) {
	compat := func(t *testing.T, args ...string) (int, string) {
		t.Helper()
		var out, errOut bytes.Buffer
		code := run(append([]string{"compat"}, args...), &out, &errOut)
		return code, out.String() + errOut.String()
	}

	t.Run("no exceptions file", func(t *testing.T) {
		r := openObjectRepo(t)
		if code, out := compat(t, "-repo", r.dir); code != 1 || !strings.Contains(out, addedY) {
			t.Fatalf("want exit 1 naming %q; got %d\n%s", addedY, code, out)
		}
	})
	t.Run("excepted entry passes", func(t *testing.T) {
		r := openObjectRepo(t)
		writeFile(t, r.dir, "compat-exceptions.json", admitY)
		if code, out := compat(t, "-repo", r.dir); code != 0 || !strings.Contains(out, "No document can carry a Spec yet.") {
			t.Fatalf("want exit 0 naming the admission and its reason; got %d\n%s", code, out)
		}
	})
	t.Run("admission a release carries passes against it and the first release", func(t *testing.T) {
		r := openObjectRepo(t)
		writeFile(t, r.dir, "compat-exceptions.json", admitY)
		r.commit("admit y")
		r.git("tag", "v0.2.0")
		code, out := compat(t, "-repo", r.dir)
		if code != 0 || !strings.Contains(out, "compared with v0.2.0") || strings.Contains(out, "excepts property") {
			t.Fatalf("against the release carrying the admission: want exit 0 with no stale entry; got %d\n%s", code, out)
		}
		code, out = compat(t, "-repo", r.dir, "-baseline", "v0.1.0")
		if code != 0 || !strings.Contains(out, "admitted by compat-exceptions.json:\n  "+addedY+" — No document can carry a Spec yet.") {
			t.Fatalf("against the first release: want exit 0 admitting the addition; got %d\n%s", code, out)
		}
	})
	// bothRuns judges r against its newest release, which must admit the
	// addition named by admitted, and against the first release, v0.1.0, which
	// must pass without refusing the entry as stale.
	bothRuns := func(t *testing.T, r *gitRepo, admitted string) {
		t.Helper()
		if code, out := compat(t, "-repo", r.dir); code != 0 || !strings.Contains(out, "admitted by compat-exceptions.json:\n  "+admitted+" — ") {
			t.Fatalf("against the newest release: want exit 0 admitting %q; got %d\n%s", admitted, code, out)
		}
		if code, out := compat(t, "-repo", r.dir, "-baseline", "v0.1.0"); code != 0 || strings.Contains(out, "excepts property") {
			t.Fatalf("against the first release: want exit 0 with no stale entry; got %d\n%s", code, out)
		}
	}
	t.Run("admission for an object added after the first release passes both runs", func(t *testing.T) {
		r := newGitRepo(t)
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", baseSchema)
		r.commit("schema")
		r.git("tag", "v0.1.0")
		withNew := strings.Replace(baseSchema, `"Spec": {`, `"New": {"type": "object", "properties": {"a": {"type": "string"}}}, "Spec": {`, 1)
		if withNew == baseSchema {
			t.Fatal("the plant did not apply")
		}
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", withNew)
		r.commit("add an open object")
		r.git("tag", "v0.2.0")
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", strings.Replace(withNew, `"properties": {"a": {"type": "string"}}`, `"properties": {"a": {"type": "string"}, "b": {"type": "integer"}}`, 1))
		writeFile(t, r.dir, "compat-exceptions.json", `{"exceptions": [{"schema": "thing-v1beta1.schema.json", "pointer": "#/$defs/New", "property": "b", "reason": "No document can carry a New yet."}]}`)
		bothRuns(t, r, `json/thing-v1beta1.schema.json #/$defs/New: property "b" added where any extra property was accepted before`)
	})
	t.Run("admission in a schema file added after the first release passes both runs", func(t *testing.T) {
		r := newGitRepo(t)
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", baseSchema)
		r.commit("schema")
		r.git("tag", "v0.1.0")
		writeFile(t, r.dir, "json/other-v1beta1.schema.json", `{"type": "object", "properties": {"a": {"type": "string"}}}`)
		r.commit("add a schema file")
		r.git("tag", "v0.2.0")
		writeFile(t, r.dir, "json/other-v1beta1.schema.json", `{"type": "object", "properties": {"a": {"type": "string"}, "b": {"type": "integer"}}}`)
		writeFile(t, r.dir, "compat-exceptions.json", `{"exceptions": [{"schema": "other-v1beta1.schema.json", "pointer": "#", "property": "b", "reason": "No document can carry an Other yet."}]}`)
		bothRuns(t, r, `json/other-v1beta1.schema.json #: property "b" added where any extra property was accepted before`)
	})
	t.Run("entry for a property added to a closed object refused as stale", func(t *testing.T) {
		r := newGitRepo(t)
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", baseSchema)
		r.commit("schema")
		r.git("tag", "v0.1.0")
		changed := strings.Replace(baseSchema, `"mode": {`, `"note": {"type": "string"}, "mode": {`, 1)
		if changed == baseSchema {
			t.Fatal("the plant did not apply")
		}
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", changed)
		writeFile(t, r.dir, "compat-exceptions.json", `{"exceptions": [{"schema": "thing-v1beta1.schema.json", "pointer": "#", "property": "note", "reason": "The object is closed."}]}`)
		code, out := compat(t, "-repo", r.dir)
		if code != 1 || !strings.Contains(out, "refused: 1 change ") || !strings.Contains(out, `json/thing-v1beta1.schema.json #: compat-exceptions.json excepts property "note"`) {
			t.Fatalf("want exit 1 refusing only the stale entry for \"note\"; got %d\n%s", code, out)
		}
	})
	t.Run("entry naming a schema file the tree lacks refused as stale", func(t *testing.T) {
		r := openObjectRepo(t)
		missing := strings.Replace(admitY, `]}`, `, {"schema": "missing-v1beta1.schema.json", "pointer": "#", "property": "x", "reason": "No such file."}]}`, 1)
		writeFile(t, r.dir, "compat-exceptions.json", missing)
		code, out := compat(t, "-repo", r.dir)
		if code != 1 || !strings.Contains(out, "refused: 1 change ") || !strings.Contains(out, `json/missing-v1beta1.schema.json #: compat-exceptions.json excepts property "x", which the schema does not declare at this pointer`) {
			t.Fatalf("want exit 1 refusing only the entry for the missing schema file; got %d\n%s", code, out)
		}
	})
	t.Run("entry naming a property neither tree declares refused as stale", func(t *testing.T) {
		r := openObjectRepo(t)
		stale := strings.Replace(admitY, `]}`, `, {"schema": "thing-v1beta1.schema.json", "pointer": "#/$defs/Spec", "property": "z", "reason": "Never added."}]}`, 1)
		writeFile(t, r.dir, "compat-exceptions.json", stale)
		code, out := compat(t, "-repo", r.dir)
		if code != 1 || !strings.Contains(out, "refused: 1 change ") || !strings.Contains(out, `json/thing-v1beta1.schema.json #/$defs/Spec: compat-exceptions.json excepts property "z"`) {
			t.Fatalf("want exit 1 refusing only the stale entry for \"z\"; got %d\n%s", code, out)
		}
	})
	t.Run("malformed file not judged", func(t *testing.T) {
		r := openObjectRepo(t)
		writeFile(t, r.dir, "compat-exceptions.json", `{"exceptions": [`)
		if code, out := compat(t, "-repo", r.dir); code != 2 || !strings.Contains(out, "nothing was judged") || !strings.Contains(out, "compat-exceptions.json") {
			t.Fatalf("want exit 2 naming the file; got %d\n%s", code, out)
		}
	})
	t.Run("-exceptions reads another file", func(t *testing.T) {
		r := openObjectRepo(t)
		other := writeFile(t, t.TempDir(), "admit.json", admitY)
		if code, out := compat(t, "-repo", r.dir, "-exceptions", other); code != 0 {
			t.Fatalf("want exit 0; got %d\n%s", code, out)
		}
	})
	t.Run("-exceptions names a missing file", func(t *testing.T) {
		r := openObjectRepo(t)
		missing := filepath.Join(t.TempDir(), "absent.json")
		if code, out := compat(t, "-repo", r.dir, "-exceptions", missing); code != 2 || !strings.Contains(out, "absent.json") {
			t.Fatalf("want exit 2 naming the file; got %d\n%s", code, out)
		}
	})
	t.Run("staged file read from the index", func(t *testing.T) {
		// The index stages only an exceptions file holding a stale entry; the
		// working tree no longer has it, so reading the working tree would pass.
		r := newGitRepo(t)
		writeFile(t, r.dir, "json/thing-v1beta1.schema.json", baseSchema)
		r.commit("schema")
		r.git("tag", "v0.1.0")
		writeFile(t, r.dir, "compat-exceptions.json", admitY)
		r.git("add", "compat-exceptions.json")
		if err := os.Remove(filepath.Join(r.dir, "compat-exceptions.json")); err != nil {
			t.Fatal(err)
		}
		code, out := compat(t, "-repo", r.dir, "-staged")
		if code != 1 || !strings.Contains(out, `#/$defs/Spec: compat-exceptions.json in the index excepts property "y"`) {
			t.Fatalf("want exit 1 naming the staged stale entry; got %d\n%s", code, out)
		}
	})
}

// TestExceptionsLoad reads a well-formed exceptions file and refuses each shape
// that would admit something other than what it seems to, one fault per case,
// without panicking.
func TestExceptionsLoad(t *testing.T) {
	got, err := loadExceptions(writeFile(t, t.TempDir(), "compat-exceptions.json", admitY))
	if err != nil {
		t.Fatal(err)
	}
	want := exception{Schema: "thing-v1beta1.schema.json", Pointer: "#/$defs/Spec", Property: "y", Reason: "No document can carry a Spec yet."}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("want [%+v]; got %+v", want, got)
	}
	if got, err := parseExceptions("compat-exceptions.json", []byte(`{"exceptions": []}`)); err != nil || len(got) != 0 {
		t.Fatalf("an empty list admits nothing and is well formed; got %v, %v", got, err)
	}
	if _, err := loadExceptions(filepath.Join(t.TempDir(), "absent.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: want an error wrapping fs.ErrNotExist; got %v", err)
	}
	entry := `{"schema": "thing-v1beta1.schema.json", "pointer": "#/$defs/Spec", "property": "y", "reason": "r"}`
	base := `{"exceptions": [` + entry + `]}`
	plant := func(from, to string) string {
		t.Helper()
		s := strings.Replace(base, from, to, 1)
		if s == base {
			t.Fatalf("the plant %q did not apply", from)
		}
		return s
	}
	for _, tc := range []struct{ name, src, want string }{
		{"not JSON", `{"exceptions": [`, "unexpected EOF"},
		{"no exceptions list", `{}`, "has no exceptions list"},
		{"unknown key", plant(`"reason": "r"}`, `"reason": "r", "note": "x"}`), `unknown field "note"`},
		{"no schema", plant(`"schema": "thing-v1beta1.schema.json"`, `"schema": ""`), "entry 1 has no schema"},
		{"no pointer", plant(`"pointer": "#/$defs/Spec"`, `"pointer": ""`), "entry 1 has no pointer"},
		{"no property", plant(`"property": "y"`, `"property": ""`), "entry 1 has no property"},
		{"blank reason", plant(`"reason": "r"`, `"reason": "  "`), "entry 1 has no reason"},
		{"schema with its directory", plant(`"schema": "thing-v1beta1.schema.json"`, `"schema": "json/thing-v1beta1.schema.json"`), "entry 1 names its schema as json/thing-v1beta1.schema.json"},
		{"pointer not a fragment", plant(`"pointer": "#/$defs/Spec"`, `"pointer": "/$defs/Spec"`), `entry 1 has the pointer "/$defs/Spec"`},
		{"repeated entry", plant(`]}`, `, `+entry+`]}`), "entry 2 repeats entry 1"},
		{"trailing data", plant(`]}`, `]} {}`), "after the exceptions object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseExceptions("compat-exceptions.json", []byte(tc.src))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.HasPrefix(err.Error(), "compat-exceptions.json: ") {
				t.Fatalf("want an error from compat-exceptions.json naming %q; got %v", tc.want, err)
			}
		})
	}
}

// TestExceptionsDeclaresProperty resolves an entry's pointer in a schema, its
// tokens unescaped and its list positions read as indices, finds the property
// only under the properties of the node the pointer leads to, and tells a
// pointer that leads to a node from one that leads nowhere.
func TestExceptionsDeclaresProperty(t *testing.T) {
	doc := mustDecode(t, `{"properties": {"a": {}}, "oneOf": [{"properties": {"b": {}}}], "$defs": {"x/y~z": {"properties": {"c": {}}}}}`)
	for _, tc := range []struct {
		pointer, name string
		want          bool
	}{
		{"#", "a", true},
		{"#", "b", false},
		{"#/oneOf/0", "b", true},
		{"#/oneOf/1", "b", false},
		{"#/oneOf/first", "b", false},
		{"#/$defs/x~1y~0z", "c", true},
		{"#/$defs/missing", "c", false},
		{"#/properties/a", "a", false},
	} {
		if got := declaresProperty(doc, tc.pointer, tc.name); got != tc.want {
			t.Errorf("declaresProperty(%s, %q) = %v; want %v", tc.pointer, tc.name, got, tc.want)
		}
	}
	for pointer, want := range map[string]bool{"#": true, "#/oneOf/0": true, "#/$defs/x~1y~0z": true, "#/$defs/missing": false, "#/oneOf/2": false} {
		if _, got := nodeAt(doc, pointer); got != want {
			t.Errorf("nodeAt(%s) found = %v; want %v", pointer, got, want)
		}
	}
	if _, got := nodeAt(nil, "#"); got {
		t.Error("nodeAt(nil, #) must find nothing: a schema the comparison did not read has no node")
	}
}

// TestRunCompatEndToEnd drives compat through run against a real repository: a
// repository with no release tag is not judged (exit 2), an API version no
// release carries passes with no baseline (exit 0), and a planted required
// addition is refused against a release tag (exit 1).
func TestRunCompatEndToEnd(t *testing.T) {
	r := newGitRepo(t)
	writeFile(t, r.dir, "json/thing-v1alpha1.schema.json", baseSchema)
	r.commit("schema")

	var out, errOut bytes.Buffer
	if code := run([]string{"compat", "-repo", r.dir}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "no release tag") {
		t.Fatalf("no release tag at all: want exit 2 saying so; got %d\n%s%s", code, out.String(), errOut.String())
	}

	r.git("tag", "v0.0.1")
	r.git("mv", "json/thing-v1alpha1.schema.json", "json/thing-v1beta1.schema.json")
	r.commit("move to v1beta1")
	out.Reset()
	errOut.Reset()
	if code := run([]string{"compat", "-repo", r.dir}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "no baseline") {
		t.Fatalf("no release carries v1beta1: want exit 0 saying no baseline; got %d\n%s%s", code, out.String(), errOut.String())
	}

	r.git("tag", "v0.1.0")
	writeFile(t, r.dir, "json/thing-v1beta1.schema.json", strings.Replace(baseSchema, `"required": ["kind"]`, `"required": ["kind", "name"]`, 1))
	out.Reset()
	errOut.Reset()
	if code := run([]string{"compat", "-repo", r.dir}, &out, &errOut); code != 1 || !strings.Contains(out.String(), `#/required: "name" added to required`) {
		t.Fatalf("planted required addition: want exit 1 naming it; got %d\n%s%s", code, out.String(), errOut.String())
	}
}

// workloadArm is the shape of the Workload schema's form arms: the endpoint
// property under else, whose subschema each case fills.
const workloadArm = `{"type": "object", "allOf": [{"if": {"properties": {"form": {"const": "reference"}}, "required": ["form"]},
  "then": {"properties": {"containers": false}},
  "else": {"required": ["containers"], "properties": {"endpoint": %s, "port": false}}}]}`

// TestCompareSchemasBooleanSubschemas changes one boolean subschema per case,
// through each keyword that holds a subschema. false accepts nothing and true
// accepts everything, so a subschema changed from false, or to true, accepts
// more and passes, and one changed to false, or from true, is refused as
// tightened.
func TestCompareSchemasBooleanSubschemas(t *testing.T) {
	accepted := []struct{ name, old, updated string }{
		{"property false to true", `{"properties": {"x": false}}`, `{"properties": {"x": true}}`},
		{"property false to a schema", `{"properties": {"x": false}}`, `{"properties": {"x": {"type": "string"}}}`},
		{"property a schema to true", `{"properties": {"x": {"type": "string"}}}`, `{"properties": {"x": true}}`},
		{"items", `{"items": false}`, `{"items": true}`},
		{"then", `{"if": {"required": ["a"]}, "then": false}`, `{"if": {"required": ["a"]}, "then": true}`},
		{"else", `{"if": {"required": ["a"]}, "else": false}`, `{"if": {"required": ["a"]}, "else": true}`},
		{"patternProperties entry", `{"patternProperties": {"^a": false}}`, `{"patternProperties": {"^a": true}}`},
		{"dependentSchemas entry", `{"dependentSchemas": {"a": false}}`, `{"dependentSchemas": {"a": true}}`},
		{"propertyNames", `{"propertyNames": false}`, `{"propertyNames": true}`},
		{"allOf branch", `{"allOf": [false]}`, `{"allOf": [true]}`},
		{"anyOf branch", `{"anyOf": [false, {"type": "string"}]}`, `{"anyOf": [true, {"type": "string"}]}`},
		{"prefixItems entry", `{"prefixItems": [false]}`, `{"prefixItems": [true]}`},
		{"inside an additionalProperties schema",
			`{"additionalProperties": {"properties": {"x": false}}}`,
			`{"additionalProperties": {"properties": {"x": true}}}`},
		{"$defs entry referenced from a positive place",
			`{"properties": {"a": {"$ref": "#/$defs/A"}}, "$defs": {"A": false}}`,
			`{"properties": {"a": {"$ref": "#/$defs/A"}}, "$defs": {"A": true}}`},
		{"oneOf branch whose branches accept different types",
			`{"oneOf": [{"type": "object", "properties": {"x": false}}, {"type": "null"}]}`,
			`{"oneOf": [{"type": "object", "properties": {"x": true}}, {"type": "null"}]}`},
		{"oneOf branch whose type its $ref leads to",
			`{"oneOf": [{"$ref": "#/$defs/O"}, {"type": "integer"}], "$defs": {"O": {"type": "object", "properties": {"x": false}}}}`,
			`{"oneOf": [{"$ref": "#/$defs/O"}, {"type": "integer"}], "$defs": {"O": {"type": "object", "properties": {"x": true}}}}`},
		{"Workload endpoint on a form other than reference", fmt.Sprintf(workloadArm, "false"), fmt.Sprintf(workloadArm, "true")},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if found := compareSchemas("s", mustDecode(t, tc.old), mustDecode(t, tc.updated)); len(found) != 0 {
				t.Fatalf("want no finding; got %v", found)
			}
		})
	}
	refused := []struct{ name, old, updated, kind string }{
		{"true to false", `{"properties": {"x": true}}`, `{"properties": {"x": false}}`, "schema tightened from true to false"},
		{"a schema to false", `{"properties": {"x": {"type": "string"}}}`, `{"properties": {"x": false}}`, `schema tightened from {"type":"string"} to false`},
		{"true to a schema", `{"properties": {"x": true}}`, `{"properties": {"x": {"type": "string"}}}`, `schema tightened from any value to {"type":"string"}`},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			found := compareSchemas("s", mustDecode(t, tc.old), mustDecode(t, tc.updated))
			if len(found) != 1 || found[0].pointer != "#/properties/x" || found[0].kind != tc.kind || found[0].unclassified {
				t.Fatalf("want one tightening at #/properties/x, %q; got %v", tc.kind, found)
			}
		})
	}
}

// TestCompareSchemasRefusesBooleanChangeInNegativePosition changes one boolean
// subschema per case where accepting more can make the schema accept less:
// under not, if or contains, in a oneOf whose branches can overlap, or in a
// $defs entry a $ref from such a place reaches. Each is refused as
// unclassified, at its pointer, naming that reason.
func TestCompareSchemasRefusesBooleanChangeInNegativePosition(t *testing.T) {
	const reason = "where accepting more can make the schema accept less"
	cases := []struct{ name, old, updated, pointer string }{
		{"under not", `{"not": false}`, `{"not": true}`, "#/not"},
		{"inside if",
			`{"if": {"properties": {"a": false}}, "then": {"required": ["b"]}}`,
			`{"if": {"properties": {"a": true}}, "then": {"required": ["b"]}}`, "#/if/properties/a"},
		{"in a oneOf branch",
			`{"oneOf": [{"properties": {"a": false}}, {"required": ["b"]}]}`,
			`{"oneOf": [{"properties": {"a": true}}, {"required": ["b"]}]}`, "#/oneOf/0/properties/a"},
		{"a oneOf branch widened onto another branch's type",
			`{"oneOf": [false, {"type": "string"}]}`,
			`{"oneOf": [true, {"type": "string"}]}`, "#/oneOf/0"},
		{"in a oneOf whose integer and number branches overlap",
			`{"oneOf": [{"type": "integer", "propertyNames": false}, {"type": "number"}]}`,
			`{"oneOf": [{"type": "integer", "propertyNames": true}, {"type": "number"}]}`, "#/oneOf/0/propertyNames"},
		{"under contains",
			`{"contains": {"properties": {"a": false}}, "maxContains": 1}`,
			`{"contains": {"properties": {"a": true}}, "maxContains": 1}`, "#/contains/properties/a"},
		{"$defs entry referenced under not",
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"properties": {"a": false}}}}`,
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"properties": {"a": true}}}}`, "#/$defs/A/properties/a"},
		{"$defs entry referenced from a positive place and under not",
			`{"properties": {"p": {"$ref": "#/$defs/A"}}, "not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"properties": {"a": false}}}}`,
			`{"properties": {"p": {"$ref": "#/$defs/A"}}, "not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"properties": {"a": true}}}}`, "#/$defs/A/properties/a"},
		{"$defs entry reached through another one referenced under not",
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"$ref": "#/$defs/B"}, "B": {"properties": {"a": false}}}}`,
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"$ref": "#/$defs/B"}, "B": {"properties": {"a": true}}}}`, "#/$defs/B/properties/a"},
		{"additionalProperties under not",
			`{"not": {"additionalProperties": false}}`,
			`{"not": {"additionalProperties": true}}`, "#/not/additionalProperties"},
		{"additionalProperties dropped in a oneOf branch",
			`{"oneOf": [{"additionalProperties": false, "properties": {"a": {}}}, {"required": ["b"]}]}`,
			`{"oneOf": [{"properties": {"a": {}}}, {"required": ["b"]}]}`, "#/oneOf/0/additionalProperties"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found := compareSchemas("s", mustDecode(t, tc.old), mustDecode(t, tc.updated))
			if len(found) != 1 || found[0].pointer != tc.pointer || !found[0].unclassified || !strings.Contains(found[0].kind, reason) {
				t.Fatalf("want one unclassified refusal at %s naming %q; got %v", tc.pointer, reason, found)
			}
		})
	}
}

// TestCompareSchemasRefusesKeywordChangeInNegativePosition changes, per case,
// one keyword a classifier judges by its direction, or adds one property,
// where accepting more can make the schema accept less: under not, if or
// contains, in a oneOf whose branches can overlap, or in a $defs entry a $ref
// from such a place reaches. In the first case of each pair the subschema
// accepts more, which a positive position passes, and the schema accepts less.
// In the second the subschema accepts less, which a positive position refuses
// as a narrowing; there it can also make the schema accept more, as a value
// that matched two branches of the oneOf, or both the then and the else of the
// if, now matches one. Each is refused as unclassified, at its pointer, naming
// that reason, and as no added property an exceptions entry could admit.
func TestCompareSchemasRefusesKeywordChangeInNegativePosition(t *testing.T) {
	const reason = "where accepting more can make the schema accept less"
	cases := []struct{ name, old, updated, pointer string }{
		{"required entry dropped under not",
			`{"not": {"required": ["a", "b"]}}`,
			`{"not": {"required": ["a"]}}`, "#/not/required"},
		{"required entry added in a oneOf branch",
			`{"oneOf": [{"required": ["a"]}, {"required": ["b"]}]}`,
			`{"oneOf": [{"required": ["a", "c"]}, {"required": ["b"]}]}`, "#/oneOf/0/required"},
		{"type widened under not",
			`{"not": {"type": "string"}}`,
			`{"not": {"type": ["string", "number"]}}`, "#/not/type"},
		{"type narrowed in a oneOf branch",
			`{"oneOf": [{"type": ["string", "number"]}, {"minimum": 0}]}`,
			`{"oneOf": [{"type": "string"}, {"minimum": 0}]}`, "#/oneOf/0/type"},
		{"enum member added under not",
			`{"not": {"enum": [1]}}`,
			`{"not": {"enum": [1, 2]}}`, "#/not/enum"},
		{"enum members removed in a oneOf branch",
			`{"oneOf": [{"enum": [1, 2, 3]}, {"enum": [3, 4]}]}`,
			`{"oneOf": [{"enum": [1]}, {"enum": [3, 4]}]}`, "#/oneOf/0/enum"},
		{"const dropped under not",
			`{"not": {"type": "integer", "const": 1}}`,
			`{"not": {"type": "integer"}}`, "#/not/const"},
		{"const changed inside if",
			`{"if": {"properties": {"k": {"const": "a"}}, "required": ["k"]}, "then": {"required": ["x"]}, "else": {"required": ["y"]}}`,
			`{"if": {"properties": {"k": {"const": "b"}}, "required": ["k"]}, "then": {"required": ["x"]}, "else": {"required": ["y"]}}`, "#/if/properties/k/const"},
		{"pattern dropped under not",
			`{"not": {"type": "string", "pattern": "^a"}}`,
			`{"not": {"type": "string"}}`, "#/not/pattern"},
		{"pattern added under contains",
			`{"contains": {"type": "string"}, "maxContains": 1}`,
			`{"contains": {"type": "string", "pattern": "^a"}, "maxContains": 1}`, "#/contains/pattern"},
		{"minimum loosened under not",
			`{"not": {"minimum": 5}}`,
			`{"not": {"minimum": 3}}`, "#/not/minimum"},
		{"maximum tightened in a oneOf branch",
			`{"oneOf": [{"type": "integer", "maximum": 10}, {"type": "integer", "minimum": 8}]}`,
			`{"oneOf": [{"type": "integer", "maximum": 6}, {"type": "integer", "minimum": 8}]}`, "#/oneOf/0/maximum"},
		{"property added to a closed object under not",
			`{"not": {"type": "object", "properties": {"a": {}}, "additionalProperties": false}}`,
			`{"not": {"type": "object", "properties": {"a": {}, "b": {}}, "additionalProperties": false}}`, "#/not/properties/b"},
		{"property added to an open object in a oneOf branch",
			`{"oneOf": [{"properties": {"a": {"type": "string"}}}, {"required": ["c"]}]}`,
			`{"oneOf": [{"properties": {"a": {"type": "string"}, "b": {"type": "integer"}}}, {"required": ["c"]}]}`, "#/oneOf/0/properties/b"},
		{"enum member added in a $defs entry referenced under not",
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"enum": [1]}}}`,
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"enum": [1, 2]}}}`, "#/$defs/A/enum"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found := compareSchemas("s", mustDecode(t, tc.old), mustDecode(t, tc.updated))
			if len(found) != 1 || found[0].pointer != tc.pointer || !found[0].unclassified || found[0].added != "" || !strings.Contains(found[0].kind, reason) {
				t.Fatalf("want one unclassified refusal at %s naming %q; got %v", tc.pointer, reason, found)
			}
		})
	}
}

// TestJudgeRefusesAKeywordChangeAnotherFileReachesUnderNot adds an enum member
// in a $defs entry: read alone the entry is positive and the change passes;
// judged beside another schema file that references it under not, the change
// is refused as unclassified, at its pointer.
func TestJudgeRefusesAKeywordChangeAnotherFileReachesUnderNot(t *testing.T) {
	target := judgement{
		path:    "json/target-v1beta1.schema.json",
		old:     mustDecode(t, `{"$defs": {"A": {"enum": [1]}}}`),
		updated: mustDecode(t, `{"$defs": {"A": {"enum": [1, 2]}}}`),
	}
	if found := judge([]judgement{target}); len(found) != 0 {
		t.Fatalf("read alone: want no finding; got %v", found)
	}
	negates := mustDecode(t, `{"not": {"$ref": "target-v1beta1.schema.json#/$defs/A"}}`)
	found := judge([]judgement{{path: "json/negates-v1beta1.schema.json", old: negates, updated: negates}, target})
	want := "json/target-v1beta1.schema.json #/$defs/A/enum: enum changed from [1] to [1,2] where accepting more can make the schema accept less"
	if len(found) != 1 || !found[0].unclassified || !strings.HasPrefix(found[0].String(), want) {
		t.Fatalf("referenced under not from another file: want one unclassified refusal starting %q; got %v", want, found)
	}
}

// TestCompareSchemasOneOfWhoseBranchesCannotMatchTogether changes one branch of
// a oneOf whose branches no value can match together, though both may accept
// objects: one branch accepts only objects and one requires a property the
// other cannot carry, or both require one whose const or enum values differ, or
// the branches accept only const or enum values the other does not. Such a
// oneOf accepts what its branches accept, so a branch that accepts more passes.
// Where a value that is not an object could match both branches, where the
// other branch accepts the property, where both can carry the same value of it,
// or where the change itself lets one value match both branches, the change is
// refused as unclassified, at its pointer.
func TestCompareSchemasOneOfWhoseBranchesCannotMatchTogether(t *testing.T) {
	const closed = `{"type": "object", "additionalProperties": false, "properties": {"y": {}}}`
	accepted := []struct{ name, old, updated string }{
		{"a branch requires a property the other's closed object lacks",
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": false}}, ` + closed + `]}`,
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": true}}, ` + closed + `]}`},
		{"an enum member added there",
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": {"enum": [1]}}}, ` + closed + `]}`,
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": {"enum": [1, 2]}}}, ` + closed + `]}`},
		{"a property added to that branch's closed object",
			`{"oneOf": [{"type": "object", "required": ["k"], "additionalProperties": false, "properties": {"k": {}}}, ` + closed + `]}`,
			`{"oneOf": [{"type": "object", "required": ["k"], "additionalProperties": false, "properties": {"k": {}, "z": {}}}, ` + closed + `]}`},
		{"a branch requires a property the other declares false",
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": false}}, {"type": "object", "properties": {"k": false}}]}`,
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": true}}, {"type": "object", "properties": {"k": false}}]}`},
		{"both require a property whose const values differ",
			`{"oneOf": [{"type": "object", "required": ["kind"], "properties": {"kind": {"const": "a"}, "x": false}}, {"type": "object", "required": ["kind"], "properties": {"kind": {"const": "b"}}}]}`,
			`{"oneOf": [{"type": "object", "required": ["kind"], "properties": {"kind": {"const": "a"}, "x": true}}, {"type": "object", "required": ["kind"], "properties": {"kind": {"const": "b"}}}]}`},
		{"branches that are a $ref, told apart by enum values a $ref leads to",
			`{"oneOf": [{"$ref": "#/$defs/A"}, {"$ref": "#/$defs/B"}], "$defs": {"A": {"type": "object", "required": ["m"], "properties": {"m": {"$ref": "#/$defs/M"}, "x": false}}, "B": {"type": "object", "required": ["m"], "properties": {"m": {"enum": ["c", "d"]}}}, "M": {"enum": ["a", "b"]}}}`,
			`{"oneOf": [{"$ref": "#/$defs/A"}, {"$ref": "#/$defs/B"}], "$defs": {"A": {"type": "object", "required": ["m"], "properties": {"m": {"$ref": "#/$defs/M"}, "x": true}}, "B": {"type": "object", "required": ["m"], "properties": {"m": {"enum": ["c", "d"]}}}, "M": {"enum": ["a", "b"]}}}`},
		{"branches whose enum values differ",
			`{"oneOf": [{"enum": [1, 2], "maximum": 1}, {"enum": [3]}]}`,
			`{"oneOf": [{"enum": [1, 2], "maximum": 2}, {"enum": [3]}]}`},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if found := compareSchemas("s", mustDecode(t, tc.old), mustDecode(t, tc.updated)); len(found) != 0 {
				t.Fatalf("want no finding; got %v", found)
			}
		})
	}
	const reason = "where accepting more can make the schema accept less"
	refused := []struct{ name, old, updated, pointer string }{
		{"the other branch accepts the property",
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": false}}, {"type": "object", "properties": {"y": {}}}]}`,
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}, "x": true}}, {"type": "object", "properties": {"y": {}}}]}`, "#/oneOf/0/properties/x"},
		{"no branch accepts only objects",
			`{"oneOf": [{"required": ["k"], "properties": {"k": {}, "x": false}}, {"additionalProperties": false, "properties": {"y": {}}}]}`,
			`{"oneOf": [{"required": ["k"], "properties": {"k": {}, "x": true}}, {"additionalProperties": false, "properties": {"y": {}}}]}`, "#/oneOf/0/properties/x"},
		{"both can carry the same const value",
			`{"oneOf": [{"type": "object", "required": ["kind"], "properties": {"kind": {"const": "a"}, "x": false}}, {"type": "object", "required": ["kind"], "properties": {"kind": {"enum": ["a", "b"]}}}]}`,
			`{"oneOf": [{"type": "object", "required": ["kind"], "properties": {"kind": {"const": "a"}, "x": true}}, {"type": "object", "required": ["kind"], "properties": {"kind": {"enum": ["a", "b"]}}}]}`, "#/oneOf/0/properties/x"},
		{"1 and 1.0 are the same value",
			`{"oneOf": [{"type": "object", "required": ["kind"], "properties": {"kind": {"const": 1}, "x": false}}, {"type": "object", "required": ["kind"], "properties": {"kind": {"const": 1.0}}}]}`,
			`{"oneOf": [{"type": "object", "required": ["kind"], "properties": {"kind": {"const": 1}, "x": true}}, {"type": "object", "required": ["kind"], "properties": {"kind": {"const": 1.0}}}]}`, "#/oneOf/0/properties/x"},
		{"the change lets one value match both branches",
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}}}, ` + closed + `]}`,
			`{"oneOf": [{"type": "object", "required": ["k"], "properties": {"k": {}}}, {"type": "object", "additionalProperties": false, "properties": {"y": {}, "k": {}}}]}`, "#/oneOf/1/properties/k"},
		{"branches whose enum values overlap",
			`{"oneOf": [{"enum": [1, 2], "maximum": 1}, {"enum": [2, 3]}]}`,
			`{"oneOf": [{"enum": [1, 2], "maximum": 2}, {"enum": [2, 3]}]}`, "#/oneOf/0/maximum"},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			found := compareSchemas("s", mustDecode(t, tc.old), mustDecode(t, tc.updated))
			if len(found) != 1 || found[0].pointer != tc.pointer || !found[0].unclassified || !strings.Contains(found[0].kind, reason) {
				t.Fatalf("want one unclassified refusal at %s naming %q; got %v", tc.pointer, reason, found)
			}
		})
	}
}

// TestRunCompatReadsReferencesAcrossSchemaFiles judges a subschema by the
// references the other compared schema files make into it: one widened in an
// object another file references from a oneOf whose branches accept different
// types passes, and one widened in a $defs entry another file references under
// not is refused.
func TestRunCompatReadsReferencesAcrossSchemaFiles(t *testing.T) {
	const target = `{"type": "object", "properties": {"x": %s}, "$defs": {"A": {"properties": {"y": %s}}}}`
	r := newGitRepo(t)
	writeFile(t, r.dir, "json/target-v1beta1.schema.json", fmt.Sprintf(target, "false", "false"))
	writeFile(t, r.dir, "json/negates-v1beta1.schema.json", `{"not": {"$ref": "target-v1beta1.schema.json#/$defs/A"}}`)
	writeFile(t, r.dir, "json/nullable-v1beta1.schema.json", `{"oneOf": [{"$ref": "target-v1beta1.schema.json"}, {"type": "null"}]}`)
	r.commit("schemas")
	r.git("tag", "v0.1.0")
	compat := func() (int, string) {
		var out, errOut bytes.Buffer
		code := run([]string{"compat", "-repo", r.dir}, &out, &errOut)
		return code, out.String() + errOut.String()
	}

	writeFile(t, r.dir, "json/target-v1beta1.schema.json", fmt.Sprintf(target, "true", "false"))
	if code, out := compat(); code != 0 {
		t.Fatalf("widened where only the oneOf of different types references it: want exit 0; got %d\n%s", code, out)
	}
	writeFile(t, r.dir, "json/target-v1beta1.schema.json", fmt.Sprintf(target, "false", "true"))
	want := "json/target-v1beta1.schema.json #/$defs/A/properties/y: schema changed from false to true where accepting more can make the schema accept less"
	if code, out := compat(); code != 1 || !strings.Contains(out, want) {
		t.Fatalf("widened in a $defs entry another file references under not: want exit 1 naming %q; got %d\n%s", want, code, out)
	}
}

// TestCompareSchemasReadsThroughALocalReference requires a subschema that is
// only a $ref to a place in its own file to be compared as the subschema it
// leads to, and each finding to name the place in the updated file where the
// change is made.
func TestCompareSchemasReadsThroughALocalReference(t *testing.T) {
	const entry = `{"type": "object", "properties": {"a": {"type": "string"}, "b": {"type": "integer"}}}`
	const entryRequiring = `{"type": "object", "required": ["a"], "properties": {"a": {"type": "string"}, "b": {"type": "integer"}}}`
	doc := func(items, defs string) string {
		return `{"type": "object", "properties": {"list": {"type": "array", "items": ` + items + `}}, "$defs": {` + defs + `}}`
	}
	type want struct {
		pointer, kind string
		unclassified  bool
	}
	cases := []struct {
		name         string
		old, updated string
		want         []want
	}{
		{
			"an inline subschema replaced by a $ref to an equal entry",
			doc(entry, `"E": `+entry),
			doc(`{"$ref": "#/$defs/E"}`, `"E": `+entry),
			nil,
		},
		{
			"a $ref to an entry that adds a required member",
			doc(entry, `"E": `+entryRequiring),
			doc(`{"$ref": "#/$defs/E"}`, `"E": `+entryRequiring),
			[]want{{pointer: "#/$defs/E/required", kind: `"a" added to required`}},
		},
		{
			"a $ref moved between two equal entries",
			doc(`{"$ref": "#/$defs/A"}`, `"A": `+entry+`, "B": `+entry),
			doc(`{"$ref": "#/$defs/B"}`, `"A": `+entry+`, "B": `+entry),
			nil,
		},
		{
			"a definition that reaches itself",
			doc(`{"$ref": "#/$defs/A"}`, `"A": {"properties": {"next": {"$ref": "#/$defs/A"}}}, "B": {"properties": {"next": {"$ref": "#/$defs/B"}}}`),
			doc(`{"$ref": "#/$defs/B"}`, `"A": {"properties": {"next": {"$ref": "#/$defs/A"}}}, "B": {"properties": {"next": {"$ref": "#/$defs/B"}}}`),
			nil,
		},
		{
			"a $ref into another file is judged as a keyword",
			doc(`{"type": "string"}`, `"E": `+entry),
			doc(`{"$ref": "other-v1beta1.schema.json#/$defs/E"}`, `"E": `+entry),
			[]want{{pointer: "#/properties/list/items/$ref", kind: "$ref added", unclassified: true}},
		},
		{
			"a $ref to a missing place is judged as a keyword",
			doc(`{"type": "string"}`, `"E": `+entry),
			doc(`{"$ref": "#/$defs/Missing"}`, `"E": `+entry),
			[]want{{pointer: "#/properties/list/items/$ref", kind: "$ref added", unclassified: true}},
		},
		{
			"a $ref reached from under not whose target changes a keyword",
			`{"not": {"$ref": "#/$defs/A"}, "$defs": {"A": {"maxLength": 5}, "B": {"maxLength": 10}}}`,
			`{"not": {"$ref": "#/$defs/B"}, "$defs": {"A": {"maxLength": 5}, "B": {"maxLength": 10}}}`,
			[]want{{pointer: "#/$defs/B/maxLength", kind: "maxLength changed from 5 to 10", unclassified: true}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			found := compareSchemas("thing-v1beta1.schema.json", mustDecode(t, tc.old), mustDecode(t, tc.updated))
			if len(found) != len(tc.want) {
				t.Fatalf("want %d findings %v; got %d: %v", len(tc.want), tc.want, len(found), found)
			}
			for i, w := range tc.want {
				f := found[i]
				if f.pointer != w.pointer || !strings.Contains(f.kind, w.kind) || f.unclassified != w.unclassified {
					t.Fatalf("finding %d: want %+v; got %+v", i, w, f)
				}
			}
		})
	}
}
