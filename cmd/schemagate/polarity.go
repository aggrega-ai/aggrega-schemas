// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

package main

import (
	"encoding/json"
	"math/big"
	"path"
	"strconv"
	"strings"
)

// A subschema that accepts more makes the whole schema accept more only where
// it sits in a positive position. Under not, accepting more in the subschema
// accepts less in the whole: not: false accepts every document, not: true none.
// Under if, it moves which of then and else applies. Under contains, it can
// count more matching items than maxContains allows. In a branch of a oneOf, it
// can make a document match two branches, which oneOf refuses, unless no value
// can match two of them. Such a position is negative here, and so is every
// subschema below one, and every subschema a $ref made from one reaches.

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

// exclusive reports whether no value can match two of branches. Such a oneOf
// accepts what its branches accept, as anyOf does, so its branches are
// positive.
func (r *positionReader) exclusive(file string, branches []any) bool {
	for i := range branches {
		for j := i + 1; j < len(branches); j++ {
			if !r.disjoint(file, branches[i], branches[j]) {
				return false
			}
		}
	}
	return true
}

// disjoint reports whether no value can match both a and b, two subschemas in
// file: each accepts only types the other does not, or only const or enum
// values the other does not, or one accepts only objects and no object can
// satisfy both, because one requires a property the other cannot carry, or
// both require one whose const or enum values differ. Every keyword read here
// constrains each value its subschema accepts, and any other keyword can only
// narrow what a subschema accepts, so a disjointness found here holds whatever
// else the two subschemas say.
func (r *positionReader) disjoint(file string, a, b any) bool {
	typesA, knownA := r.types(file, a, map[string]bool{})
	typesB, knownB := r.types(file, b, map[string]bool{})
	if knownA && knownB && !overlap(typesA, typesB) {
		return true
	}
	valuesA, okA := r.values(file, a)
	valuesB, okB := r.values(file, b)
	if okA && okB && !shareValue(valuesA, valuesB) {
		return true
	}
	if !(knownA && onlyObjects(typesA)) && !(knownB && onlyObjects(typesB)) {
		// A value that is not an object meets neither required nor properties,
		// so it could match both.
		return false
	}
	fileA, objectA := r.shape(file, a)
	fileB, objectB := r.shape(file, b)
	if objectA == nil || objectB == nil {
		return false
	}
	requiredA, requiredB := requiredNames(objectA), requiredNames(objectB)
	for _, name := range requiredA {
		if forbids(objectB, name) {
			return true
		}
	}
	for _, name := range requiredB {
		if forbids(objectA, name) {
			return true
		}
	}
	propertiesA, propertiesB := asMap(objectA["properties"]), asMap(objectB["properties"])
	for _, name := range requiredA {
		if !containsString(requiredB, name) {
			continue
		}
		valuesA, okA := r.values(fileA, propertiesA[name])
		valuesB, okB := r.values(fileB, propertiesB[name])
		if okA && okB && !shareValue(valuesA, valuesB) {
			return true
		}
	}
	return false
}

// shape returns the object subschema node reads as, and the file it sits in: a
// subschema that is a $ref and nothing else besides annotations reads as the
// subschema the $ref leads to. It returns nil for a boolean schema, for a $ref
// that leads to no subschema, and for a cycle of such references.
func (r *positionReader) shape(file string, node any) (string, map[string]any) {
	seen := map[string]bool{}
	for {
		m, ok := node.(map[string]any)
		if !ok {
			return file, nil
		}
		ref, isRef := m["$ref"].(string)
		if !isRef || !onlyReference(m) {
			return file, m
		}
		targetFile, target := r.resolve(file, ref)
		key := targetFile + target
		if seen[key] {
			return file, nil
		}
		seen[key] = true
		next, ok := nodeAt(r.docs[targetFile], target)
		if !ok {
			return file, nil
		}
		file, node = targetFile, next
	}
}

// onlyReference reports whether a subschema carries no keyword but $ref and
// annotations.
func onlyReference(m map[string]any) bool {
	for _, kw := range sortedKeys(m) {
		if kw != "$ref" && !isAnnotation(kw) {
			return false
		}
	}
	return true
}

// values returns the values a subschema in file accepts at most, read from its
// const or its enum, and whether it names them.
func (r *positionReader) values(file string, node any) ([]any, bool) {
	_, m := r.shape(file, node)
	if m == nil {
		return nil, false
	}
	if v, ok := m["const"]; ok {
		return []any{v}, true
	}
	if list, ok := m["enum"].([]any); ok {
		return list, true
	}
	return nil, false
}

// forbids reports whether an object subschema refuses every object carrying a
// property under name: it declares that property false, or declares no such
// property and accepts no extra one under that name.
func forbids(object map[string]any, name string) bool {
	if p, declared := asMap(object["properties"])[name]; declared {
		return p == false
	}
	return !acceptedExtra(object, name)
}

func requiredNames(object map[string]any) []string {
	var names []string
	for _, v := range asList(object["required"]) {
		if s, ok := v.(string); ok {
			names = append(names, s)
		}
	}
	return names
}

func onlyObjects(types map[string]bool) bool {
	return len(types) == 1 && types["object"]
}

// shareValue reports whether a value of one list may equal a value of the
// other.
func shareValue(a, b []any) bool {
	for _, x := range a {
		for _, y := range b {
			if !surelyDifferent(x, y) {
				return true
			}
		}
	}
	return false
}

// surelyDifferent reports whether two JSON values, decoded with their numbers
// as written, can be told unequal: values of different JSON types, two strings
// or two booleans that differ, or two numbers of different value, so that 1 and
// 1.0 are equal. Two arrays or two objects are not told apart.
func surelyDifferent(x, y any) bool {
	switch a := x.(type) {
	case string:
		b, ok := y.(string)
		return !ok || a != b
	case bool:
		b, ok := y.(bool)
		return !ok || a != b
	case json.Number:
		b, ok := y.(json.Number)
		if !ok {
			return true
		}
		ra, okA := new(big.Rat).SetString(a.String())
		rb, okB := new(big.Rat).SetString(b.String())
		return okA && okB && ra.Cmp(rb) != 0
	case nil:
		return y != nil
	case []any:
		_, ok := y.([]any)
		return !ok
	case map[string]any:
		_, ok := y.(map[string]any)
		return !ok
	}
	return false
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
