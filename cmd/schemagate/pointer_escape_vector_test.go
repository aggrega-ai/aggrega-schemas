// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// pointerEscapeVector is this repository's copy of the shared JSON Pointer token
// escape vector. It is a deliberate byte-for-byte copy of aggrega-abi's
// testdata/pointer_escape.json: this repository's CI checks out no aggrega-abi, so
// the tests here read the copy, and TestPointerEscapeVectorEqualsTheCanonicalFile
// is the cross-check that it still equals the canonical file.
//
//go:embed testdata/pointer_escape.json
var pointerEscapeVector []byte

type pointerEscapeCase struct {
	Name    string `json:"name"`
	Token   string `json:"token"`
	Escaped string `json:"escaped"`
}

func pointerEscapeCases(t *testing.T) []pointerEscapeCase {
	t.Helper()
	var doc struct {
		Cases []pointerEscapeCase `json:"cases"`
	}
	if err := json.Unmarshal(pointerEscapeVector, &doc); err != nil {
		t.Fatalf("the pointer escape vector does not parse: %v", err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("the pointer escape vector holds no case")
	}
	return doc.Cases
}

// TestEscapePointerMatchesTheVector holds the token escape to the shared vector.
func TestEscapePointerMatchesTheVector(t *testing.T) {
	for _, c := range pointerEscapeCases(t) {
		if got := escapePointer(c.Token); got != c.Escaped {
			t.Errorf("case %q: escapePointer(%q) = %q, want %q", c.Name, c.Token, got, c.Escaped)
		}
	}
}

// TestNodeAtUnescapesEveryVectorToken holds the pointer reader to the shared
// vector: a pointer carrying an escaped token reaches the member stored under the
// unescaped key.
func TestNodeAtUnescapesEveryVectorToken(t *testing.T) {
	for _, c := range pointerEscapeCases(t) {
		got, ok := nodeAt(map[string]any{c.Token: "leaf"}, "#/"+c.Escaped)
		if !ok || got != "leaf" {
			t.Errorf("case %q: nodeAt(#/%s) = %v, %v; want the member under %q", c.Name, c.Escaped, got, ok, c.Token)
		}
	}
}

// TestPointerEscapeVectorEqualsTheCanonicalFile holds the copy to aggrega-abi's
// testdata/pointer_escape.json byte for byte. It skips, naming the canonical path,
// when aggrega-abi is not checked out beside this repository.
func TestPointerEscapeVectorEqualsTheCanonicalFile(t *testing.T) {
	path, err := filepath.Abs(filepath.Join("..", "..", "..", "aggrega-abi", "testdata", "pointer_escape.json"))
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("aggrega-abi is not checked out beside this repository; the canonical vector is %s", path)
	}
	if err != nil {
		t.Fatalf("aggrega-abi is checked out but its vector cannot be read: %v", err)
	}
	if !bytes.Equal(pointerEscapeVector, canonical) {
		t.Fatal("cmd/schemagate/testdata/pointer_escape.json differs from aggrega-abi/testdata/pointer_escape.json; copy the canonical file over it")
	}
}
