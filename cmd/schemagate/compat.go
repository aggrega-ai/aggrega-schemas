// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// finding is one change a comparison refuses: the schema file, the JSON
// pointer of the node that changed, and the kind of change in words.
// unclassified marks a change to a keyword this check does not classify as
// additive or breaking; such a change is refused too, so that only the kinds
// known to be additive pass. added names the property of a property added to
// an object that accepted any extra property under its name before, the one
// kind an exceptions entry can admit.
type finding struct {
	schema       string
	pointer      string
	kind         string
	unclassified bool
	added        string
}

func (f finding) String() string {
	return fmt.Sprintf("%s %s: %s", f.schema, f.pointer, f.kind)
}

// annotationKeywords validate nothing: a document valid before a change to one
// of them is valid after it and means the same. Keywords spelled with the x-
// prefix are annotations as well (see isAnnotation).
var annotationKeywords = map[string]bool{
	"description": true,
	"title":       true,
	"$comment":    true,
	"examples":    true,
}

// schemaValued keywords hold one subschema each; when both sides carry one it
// is compared as a schema.
var schemaValued = map[string]bool{
	"items":            true,
	"not":              true,
	"if":               true,
	"then":             true,
	"else":             true,
	"contains":         true,
	"propertyNames":    true,
	"additionalItems":  true,
	"unevaluatedItems": true,
}

// schemaMapValued keywords hold a map from a name to a subschema.
var schemaMapValued = map[string]bool{
	"patternProperties": true,
	"dependentSchemas":  true,
}

// schemaListValued keywords hold a list of subschemas, compared position by
// position.
var schemaListValued = map[string]bool{
	"oneOf":       true,
	"anyOf":       true,
	"allOf":       true,
	"prefixItems": true,
}

func isAnnotation(keyword string) bool {
	return annotationKeywords[keyword] || strings.HasPrefix(keyword, "x-")
}

// decodeSchema parses one schema document, keeping every number as written so
// that two numbers compare exactly.
func decodeSchema(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// compareSchemas returns every change from old to updated that a document valid
// against old could fail, in a deterministic order. schema names the file in
// each finding. It reads the schema alone, so a $ref another schema file makes
// into it is not seen; compareWithin takes the positions of a whole set.
func compareSchemas(schema string, old, updated any) []finding {
	name := path.Base(schema)
	return compareWithin(schema, old, updated, negativeIn(map[string]any{name: old}), negativeIn(map[string]any{name: updated}))
}

// compareWithin is compareSchemas for a schema read as one of a set:
// oldNegative and newNegative hold the negative positions of the old and the
// updated set, keyed by file name, schema's own name among them.
func compareWithin(schema string, old, updated any, oldNegative, newNegative negativePositions) []finding {
	c := &comparer{
		schema:   schema,
		file:     path.Base(schema),
		negative: [2]negativePositions{oldNegative, newNegative},
		docs:     [2]any{old, updated},
		followed: map[[2]string]bool{},
	}
	c.node("#", old, updated)
	return c.found
}

type comparer struct {
	schema string
	found  []finding
	// file is the schema's file name, and negative the negative positions of
	// the old and of the updated schema set.
	file     string
	negative [2]negativePositions
	// docs holds the old and the updated document, in which a $ref to a place
	// in its own file is resolved.
	docs [2]any
	// through holds, innermost last, each $ref the comparison is reading
	// through: the pointer the comparison stands at, and where the two
	// subschemas compared there sit in the old and in the updated document.
	through []followedReference
	// followed holds each pair of places, in the old and in the updated
	// document, the comparison has reached through a $ref, so that a
	// definition reaching itself is compared once.
	followed map[[2]string]bool
}

// followedReference is one $ref the comparison reads through: at pointer it
// compares the subschema at at[0] in the old document with the one at at[1] in
// the updated document.
type followedReference struct {
	pointer string
	at      [2]string
}

// place returns where the subschema the comparison stands at, at pointer, sits
// in the old (side 0) or in the updated (side 1) document.
func (c *comparer) place(side int, pointer string) string {
	for i := len(c.through) - 1; i >= 0; i-- {
		t := c.through[i]
		if pointer == t.pointer || strings.HasPrefix(pointer, t.pointer+"/") {
			return t.at[side] + pointer[len(t.pointer):]
		}
	}
	return pointer
}

// inNegativePosition reports whether the subschema at pointer is in a negative
// position in the old or in the updated schema.
func (c *comparer) inNegativePosition(pointer string) bool {
	return c.negative[0].covers(c.file, c.place(0, pointer)) || c.negative[1].covers(c.file, c.place(1, pointer))
}

// refuseInNegativePosition refuses, as unclassified, a change at pointer that
// sits in a negative position, described by change: there accepting more can
// make the schema accept less, and accepting less can do the same, so whether
// the change narrows the schema is not decided here.
func (c *comparer) refuseInNegativePosition(pointer, change string) {
	c.unclassified(pointer, change+" where accepting more can make the schema accept less: under not, if or contains, in a oneOf whose branches can overlap, or reached by a $ref from there")
}

// refuse and unclassified record a finding at the place in the updated
// document the comparison stands at, pointer, which is where the change is
// made.
func (c *comparer) refuse(pointer, kind string) {
	c.found = append(c.found, finding{schema: c.schema, pointer: c.place(1, pointer), kind: kind})
}

func (c *comparer) unclassified(pointer, kind string) {
	c.found = append(c.found, finding{schema: c.schema, pointer: c.place(1, pointer), kind: kind, unclassified: true})
}

// node compares two schema nodes found at the same pointer.
func (c *comparer) node(pointer string, old, updated any) {
	if reflect.DeepEqual(old, updated) {
		return
	}
	if c.throughReference(pointer, old, updated) {
		return
	}
	oldMap, oldIsMap := old.(map[string]any)
	newMap, newIsMap := updated.(map[string]any)
	if !oldIsMap || !newIsMap {
		if !c.booleanSchema(pointer, "schema", old, updated) {
			c.unclassified(pointer, fmt.Sprintf("schema changed from %s to %s", render(old), render(updated)))
		}
		return
	}
	for _, kw := range unionKeys(oldMap, newMap) {
		ov, inOld := oldMap[kw]
		nv, inNew := newMap[kw]
		if inOld && inNew && reflect.DeepEqual(ov, nv) {
			continue
		}
		at := pointer + "/" + escapePointer(kw)
		switch {
		case isAnnotation(kw):
			// Validates nothing.
		case kw == "properties":
			c.properties(pointer, oldMap, asMap(ov), asMap(nv))
		case kw == "$defs":
			c.defs(at, asMap(ov), asMap(nv))
		case kw == "additionalProperties":
			c.additionalProperties(at, ov, inOld, nv, inNew)
		case schemaValued[kw]:
			if inOld && inNew {
				c.node(at, ov, nv)
			} else {
				c.unclassified(at, presenceChange(kw, inOld))
			}
		case schemaMapValued[kw]:
			c.schemaMap(at, kw, ov, inOld, nv, inNew)
		case schemaListValued[kw]:
			c.schemaList(at, kw, ov, inOld, nv, inNew)
		case c.inNegativePosition(pointer):
			// Every classifier below judges a change by its direction, which
			// holds only in a positive position.
			c.refuseInNegativePosition(at, keywordChange(kw, ov, inOld, nv, inNew))
		case kw == "required":
			c.required(at, ov, nv)
		case kw == "type":
			c.typeKeyword(at, ov, inOld, nv, inNew)
		case kw == "enum":
			c.enum(at, ov, inOld, nv, inNew)
		case kw == "const":
			c.constKeyword(at, ov, inOld, nv, inNew)
		case kw == "pattern":
			c.pattern(at, ov, inOld, nv, inNew)
		case kw == "minimum":
			c.bound(at, kw, ov, inOld, nv, inNew, +1)
		case kw == "maximum":
			c.bound(at, kw, ov, inOld, nv, inNew, -1)
		default:
			c.unclassified(at, keywordChange(kw, ov, inOld, nv, inNew))
		}
	}
}

// throughReference compares old and updated, the subschemas at pointer, as the
// subschemas they lead to when either is a $ref to a place in its own document
// carrying nothing else but annotations, and reports whether it did. Such a
// subschema accepts exactly what the one it leads to accepts, so a subschema
// replaced by a $ref to an equal $defs entry, or a $ref moved to an equal
// entry, changes nothing a document can fail. Two such references spelled
// alike lead to one place in each document, where that subschema is compared
// in its own right, so they are not followed; a $ref into another file, or to
// a place its document lacks, is not followed either, and is judged as a
// keyword.
func (c *comparer) throughReference(pointer string, old, updated any) bool {
	refs := [2]string{localReference(old), localReference(updated)}
	if refs[0] == refs[1] {
		return false
	}
	nodes := [2]any{old, updated}
	at := [2]string{c.place(0, pointer), c.place(1, pointer)}
	for side, ref := range refs {
		if ref == "" {
			continue
		}
		target, ok := nodeAt(c.docs[side], ref)
		if !ok {
			return false
		}
		nodes[side], at[side] = target, ref
	}
	if c.followed[at] {
		return true
	}
	c.followed[at] = true
	c.through = append(c.through, followedReference{pointer: pointer, at: at})
	c.node(pointer, nodes[0], nodes[1])
	c.through = c.through[:len(c.through)-1]
	return true
}

// localReference returns the JSON pointer the $ref of node names in node's own
// document when node carries nothing but that $ref and annotations, and the
// empty string otherwise.
func localReference(node any) string {
	m, ok := node.(map[string]any)
	if !ok || !onlyReference(m) {
		return ""
	}
	ref, _ := m["$ref"].(string)
	if ref != "#" && !strings.HasPrefix(ref, "#/") {
		return ""
	}
	return ref
}

// properties compares the properties keyword of the object at pointer, whose
// old node is oldObject. A removed property is refused wherever the object
// sits. A property only in updated is an added property; when it is also added
// to required, the required comparison refuses it. When the old object
// accepted an extra property under its name, a document written before may
// already carry that name with a value the added property refuses, so the
// addition is refused, at the object's pointer. Where the object sits in a
// negative position, an added property is refused whatever the old object
// accepted, at the property's pointer: there an object that accepts a
// property it refused before, or refuses a value it accepted, can make the
// schema accept less.
func (c *comparer) properties(object string, oldObject, old, updated map[string]any) {
	pointer := object + "/properties"
	for _, name := range sortedKeys(old) {
		nv, ok := updated[name]
		at := pointer + "/" + escapePointer(name)
		if !ok {
			c.refuse(at, fmt.Sprintf("property %q removed or renamed", name))
			continue
		}
		c.node(at, old[name], nv)
	}
	for _, name := range sortedKeys(updated) {
		if _, ok := old[name]; ok {
			continue
		}
		switch {
		case c.inNegativePosition(object):
			c.refuseInNegativePosition(pointer+"/"+escapePointer(name), fmt.Sprintf("property %q added", name))
		case acceptedExtra(oldObject, name):
			c.found = append(c.found, finding{
				schema:  c.schema,
				pointer: c.place(1, object),
				kind:    fmt.Sprintf("property %q added where any extra property was accepted before", name),
				added:   name,
			})
		}
	}
}

// acceptedExtra reports whether an object accepted a property it did not
// declare under name: its additionalProperties is absent, true or a schema, or
// name matches one of its patternProperties. A pattern Go's regular
// expressions cannot compile is taken to match, since whether it does is not
// decided here.
func acceptedExtra(object map[string]any, name string) bool {
	if b, ok := object["additionalProperties"].(bool); !ok || b {
		return true
	}
	for pattern := range asMap(object["patternProperties"]) {
		re, err := regexp.Compile(pattern)
		if err != nil || re.MatchString(name) {
			return true
		}
	}
	return false
}

func (c *comparer) defs(pointer string, old, updated map[string]any) {
	for _, name := range sortedKeys(old) {
		nv, ok := updated[name]
		at := pointer + "/" + escapePointer(name)
		if !ok {
			c.refuse(at, fmt.Sprintf("$defs entry %q removed", name))
			continue
		}
		c.node(at, old[name], nv)
	}
}

func (c *comparer) required(pointer string, old, updated any) {
	before := map[string]bool{}
	for _, v := range asList(old) {
		if s, ok := v.(string); ok {
			before[s] = true
		}
	}
	for _, v := range asList(updated) {
		s, ok := v.(string)
		if ok && !before[s] {
			c.refuse(pointer, fmt.Sprintf("%q added to required", s))
		}
	}
}

func (c *comparer) typeKeyword(pointer string, old any, inOld bool, updated any, inNew bool) {
	if !inNew {
		return // no type constraint accepts every type
	}
	if !inOld {
		c.refuse(pointer, fmt.Sprintf("type narrowed: any type before, %s now", render(updated)))
		return
	}
	accepted := map[string]bool{}
	for _, t := range typeList(updated) {
		accepted[t] = true
	}
	for _, t := range typeList(old) {
		if accepted[t] || (t == "integer" && accepted["number"]) {
			continue
		}
		c.refuse(pointer, fmt.Sprintf("type narrowed: %q no longer accepted", t))
	}
}

func (c *comparer) enum(pointer string, old any, inOld bool, updated any, inNew bool) {
	if !inNew {
		return // dropping the enum accepts every value
	}
	if !inOld {
		c.refuse(pointer, fmt.Sprintf("enum added: only %s accepted now", render(updated)))
		return
	}
	newMembers := asList(updated)
	for _, m := range asList(old) {
		if !containsValue(newMembers, m) {
			c.refuse(pointer, fmt.Sprintf("enum member %s removed", render(m)))
		}
	}
}

func (c *comparer) constKeyword(pointer string, old any, inOld bool, updated any, inNew bool) {
	switch {
	case !inNew:
		return // dropping the const accepts every value
	case !inOld:
		c.refuse(pointer, fmt.Sprintf("const added: only %s accepted now", render(updated)))
	default:
		c.refuse(pointer, fmt.Sprintf("const changed from %s to %s", render(old), render(updated)))
	}
}

func (c *comparer) pattern(pointer string, old any, inOld bool, updated any, inNew bool) {
	switch {
	case !inNew:
		return // dropping the pattern accepts every string
	case !inOld:
		c.refuse(pointer, fmt.Sprintf("pattern added: %s", render(updated)))
	default:
		// Whether one regular expression accepts everything another does is not
		// decided here, so any change to a pattern is treated as a tightening.
		c.refuse(pointer, fmt.Sprintf("pattern changed from %s to %s", render(old), render(updated)))
	}
}

// bound compares minimum (direction +1: a larger value tightens) or maximum
// (direction -1: a smaller value tightens).
func (c *comparer) bound(pointer, kw string, old any, inOld bool, updated any, inNew bool, direction int) {
	if !inNew {
		return
	}
	if !inOld {
		c.refuse(pointer, fmt.Sprintf("%s added: %s", kw, render(updated)))
		return
	}
	o, okOld := asFloat(old)
	n, okNew := asFloat(updated)
	if !okOld || !okNew {
		c.unclassified(pointer, fmt.Sprintf("%s changed from %s to %s", kw, render(old), render(updated)))
		return
	}
	if (direction > 0 && n > o) || (direction < 0 && n < o) {
		c.refuse(pointer, fmt.Sprintf("%s tightened from %s to %s", kw, render(old), render(updated)))
	}
}

func (c *comparer) additionalProperties(pointer string, old any, inOld bool, updated any, inNew bool) {
	// An absent additionalProperties accepts any extra property, as true does.
	if !inOld {
		old = true
	}
	if !inNew {
		updated = true
	}
	if reflect.DeepEqual(old, updated) {
		return
	}
	if !c.booleanSchema(pointer, "additionalProperties", old, updated) {
		c.node(pointer, old, updated)
	}
}

// booleanSchema classifies a changed subschema at pointer, named what in a
// refusal, when one side is a boolean schema and the other a boolean or an
// object schema, and reports whether it did: false accepts nothing and true
// accepts everything. Changed from false, or to true, the subschema accepts
// more and passes; changed to false, or from true, it is tightened and refused.
// In a negative position accepting more can make the schema accept less, so a
// change there is refused as unclassified.
func (c *comparer) booleanSchema(pointer, what string, old, updated any) bool {
	oldBool, oldIsBool := old.(bool)
	newBool, newIsBool := updated.(bool)
	_, oldIsMap := old.(map[string]any)
	_, newIsMap := updated.(map[string]any)
	switch {
	case !oldIsBool && !newIsBool, !oldIsBool && !oldIsMap, !newIsBool && !newIsMap:
		return false
	case c.inNegativePosition(pointer):
		c.refuseInNegativePosition(pointer, fmt.Sprintf("%s changed from %s to %s", what, render(old), render(updated)))
	case oldIsBool && !oldBool:
		// Nothing was accepted before, so nothing can be lost.
	case newIsBool && newBool:
		// Everything is accepted now.
	case newIsBool:
		c.refuse(pointer, fmt.Sprintf("%s tightened from %s to false", what, render(old)))
	default:
		c.refuse(pointer, fmt.Sprintf("%s tightened from any value to %s", what, render(updated)))
	}
	return true
}

func (c *comparer) schemaMap(pointer, kw string, old any, inOld bool, updated any, inNew bool) {
	if !inOld || !inNew {
		c.unclassified(pointer, presenceChange(kw, inOld))
		return
	}
	om, nm := asMap(old), asMap(updated)
	for _, name := range unionKeys(om, nm) {
		ov, a := om[name]
		nv, b := nm[name]
		at := pointer + "/" + escapePointer(name)
		if a && b {
			c.node(at, ov, nv)
			continue
		}
		c.unclassified(at, presenceChange(kw+" entry "+strconv.Quote(name), a))
	}
}

func (c *comparer) schemaList(pointer, kw string, old any, inOld bool, updated any, inNew bool) {
	if !inOld || !inNew {
		c.unclassified(pointer, presenceChange(kw, inOld))
		return
	}
	ol, nl := asList(old), asList(updated)
	if len(ol) != len(nl) {
		c.unclassified(pointer, fmt.Sprintf("%s changed from %d to %d branches", kw, len(ol), len(nl)))
		return
	}
	for i := range ol {
		c.node(pointer+"/"+strconv.Itoa(i), ol[i], nl[i])
	}
}

// keywordChange describes a change to the keyword kw: its old and new value
// when both sides carry it, its addition or its removal otherwise.
func keywordChange(kw string, old any, inOld bool, updated any, inNew bool) string {
	if inOld && inNew {
		return fmt.Sprintf("%s changed from %s to %s", kw, render(old), render(updated))
	}
	return presenceChange(kw, inOld)
}

func presenceChange(what string, wasPresent bool) string {
	if wasPresent {
		return what + " removed"
	}
	return what + " added"
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func asFloat(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	f, err := n.Float64()
	return f, err == nil
}

func typeList(v any) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	var out []string
	for _, e := range asList(v) {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func containsValue(list []any, v any) bool {
	for _, e := range list {
		if reflect.DeepEqual(e, v) {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func unionKeys(a, b map[string]any) []string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range []map[string]any{a, b} {
		for k := range m {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// escapePointer escapes one JSON pointer reference token.
//
// This module requires no other module, so it carries its own copy of the escape; the
// vector in testdata/pointer_escape.json, a copy of the shared one, pins its result.
func escapePointer(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

// render prints a JSON value compactly for a message.
func render(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
