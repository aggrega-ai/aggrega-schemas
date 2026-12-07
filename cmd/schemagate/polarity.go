// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

package main

import (
	"path"
	"strconv"
	"strings"
)

// A subschema that accepts more makes the whole schema accept more only where
// it sits in a positive position. Under not, accepting more in the subschema
// accepts less in the whole: not: false accepts every document, not: true none.
// Under if, it moves which of then and else applies. Under contains, it can
// count more matching items than maxContains allows. In a branch of a oneOf, it
// can make a document match two branches, which oneOf refuses. Such a position
// is negative here, and so is every subschema below one, and every subschema a
// $ref made from one reaches.

// reversingKeywords hold a subschema in a negative position.
var reversingKeywords = map[string]bool{
	"not":      true,
	"if":       true,
	"contains": true,
}

// negativePositions holds, by schema file name, the pointers of the subschemas
// in a negative position. A subschema below one of them is in a negative
// position too.
type negativePositions map[string]map[string]bool

// covers reports whether the subschema at pointer in file is in a negative
// position: it, or a subschema it sits in, is held.
func (n negativePositions) covers(file, pointer string) bool {
	held := n[file]
	for p := pointer; ; {
		if held[p] {
			return true
		}
		i := strings.LastIndex(p, "/")
		if i < 0 {
			return false
		}
		p = p[:i]
	}
}

func (n negativePositions) hold(file, pointer string) {
	if n[file] == nil {
		n[file] = map[string]bool{}
	}
	n[file][pointer] = true
}

// reference is one $ref: the file and pointer of the subschema carrying it, the
// file and pointer it names, and whether its own place is positive in its file.
type reference struct {
	file, pointer      string
	targetFile, target string
	positive           bool
}

type positionReader struct {
	docs     map[string]any
	negative negativePositions
	refs     []reference
}

// negativeIn returns the negative positions of a set of schema documents keyed
// by file name. A $ref names another file by its file name, as the published
// schemas do. A subschema a $ref reaches takes the position of every reference
// to it: it is negative when one reference sits in a negative position, so a
// $defs entry is positive only when every reference to it is. A reference from
// a file outside the set is not seen.
func negativeIn(docs map[string]any) negativePositions {
	r := &positionReader{docs: docs, negative: negativePositions{}}
	for _, name := range sortedKeys(docs) {
		r.walk(name, docs[name], "#", true)
	}
	for changed := true; changed; {
		changed = false
		for _, ref := range r.refs {
			if r.negative.covers(ref.targetFile, ref.target) {
				continue
			}
			if ref.positive && !r.negative.covers(ref.file, ref.pointer) {
				continue
			}
			r.negative.hold(ref.targetFile, ref.target)
			changed = true
		}
	}
	return r.negative
}

// walk reads the subschema node at pointer in file, whose place is positive or
// not, and every subschema in it.
func (r *positionReader) walk(file string, node any, pointer string, positive bool) {
	if !positive {
		r.negative.hold(file, pointer)
	}
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		targetFile, target := r.resolve(file, ref)
		r.refs = append(r.refs, reference{file: file, pointer: pointer, targetFile: targetFile, target: target, positive: positive})
	}
	for _, kw := range sortedKeys(m) {
		at := pointer + "/" + escapePointer(kw)
		switch {
		case kw == "$defs" || kw == "definitions":
			// An entry applies only where a $ref names it, so it takes the
			// position of its references.
			entries := asMap(m[kw])
			for _, name := range sortedKeys(entries) {
				r.walk(file, entries[name], at+"/"+escapePointer(name), true)
			}
		case kw == "properties" || schemaMapValued[kw]:
			entries := asMap(m[kw])
			for _, name := range sortedKeys(entries) {
				r.walk(file, entries[name], at+"/"+escapePointer(name), positive)
			}
		case kw == "additionalProperties" || kw == "unevaluatedProperties" || schemaValued[kw]:
			r.walk(file, m[kw], at, positive && !reversingKeywords[kw])
		case schemaListValued[kw]:
			branches := asList(m[kw])
			inner := positive && (kw != "oneOf" || r.exclusive(file, branches))
			for i, b := range branches {
				r.walk(file, b, at+"/"+strconv.Itoa(i), inner)
			}
		}
	}
}

// resolve returns the file and the pointer a $ref in file names. A fragment
// that is not a JSON pointer, or that leads to no subschema, is taken to name
// the whole file.
func (r *positionReader) resolve(file, ref string) (string, string) {
	target, fragment, _ := strings.Cut(ref, "#")
	targetFile := file
	if target != "" {
		targetFile = path.Base(target)
	}
	pointer := "#" + fragment
	if _, ok := nodeAt(r.docs[targetFile], pointer); !ok || (fragment != "" && !strings.HasPrefix(fragment, "/")) {
		pointer = "#"
	}
	return targetFile, pointer
}

// exclusive reports whether no value can match two of branches, because each
// branch accepts only types no other branch accepts. Such a oneOf accepts what
// its branches accept, as anyOf does, so its branches are positive.
func (r *positionReader) exclusive(file string, branches []any) bool {
	sets := make([]map[string]bool, len(branches))
	for i, b := range branches {
		set, known := r.types(file, b, map[string]bool{})
		if !known {
			return false
		}
		sets[i] = set
	}
	for i := range sets {
		for j := i + 1; j < len(sets); j++ {
			if overlap(sets[i], sets[j]) {
				return false
			}
		}
	}
	return true
}

// types returns the JSON types a subschema in file can accept, read from its
// type keyword or from what its $ref leads to, and whether they are known: a
// subschema with neither, true, or a cycle of references accepts types not
// known here. false accepts none. seen holds the references followed so far.
func (r *positionReader) types(file string, node any, seen map[string]bool) (map[string]bool, bool) {
	switch n := node.(type) {
	case bool:
		if n {
			return nil, false
		}
		return map[string]bool{}, true
	case map[string]any:
		if t, ok := n["type"]; ok {
			set := map[string]bool{}
			for _, name := range typeList(t) {
				set[name] = true
			}
			return set, len(set) > 0
		}
		if ref, ok := n["$ref"].(string); ok {
			targetFile, target := r.resolve(file, ref)
			key := targetFile + target
			if seen[key] {
				return nil, false
			}
			seen[key] = true
			next, ok := nodeAt(r.docs[targetFile], target)
			if !ok {
				return nil, false
			}
			return r.types(targetFile, next, seen)
		}
	}
	return nil, false
}

// overlap reports whether a value of one type set can be a value of the other;
// every integer is a number.
func overlap(a, b map[string]bool) bool {
	for t := range a {
		if b[t] || (t == "integer" && b["number"]) || (t == "number" && b["integer"]) {
			return true
		}
	}
	return false
}
