// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Cognitio s.r.l.

package schemas

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The workspace configuration schema declares the entries of plugins.runtime
// and of plugins.runtime_append in place, once in each list. The two lists take
// the same entries, so the two item schemas must stay equal: an entry one list
// admits and the other refuses would make moving it from one file's runtime to
// a nearer file's runtime_append change whether the configuration loads.

const (
	runtimeEntriesPointer       = "#/properties/plugins/properties/runtime/items"
	runtimeAppendEntriesPointer = "#/properties/plugins/properties/runtime_append/items"
)

// TestConfigRuntimeListsDeclareOneEntryShape fails when the item schema of
// plugins.runtime_append differs from the item schema of plugins.runtime,
// naming the first place they differ.
func TestConfigRuntimeListsDeclareOneEntryShape(t *testing.T) {
	t.Parallel()
	difference, err := runtimeEntryShapesDiffer(AggregaConfigV1beta1)
	if err != nil {
		t.Fatal(err)
	}
	if difference != "" {
		t.Fatalf("the entries of plugins.runtime_append (%s) differ from the entries of plugins.runtime (%s): %s; "+
			"the two lists take the same entries, so change both item schemas together",
			runtimeAppendEntriesPointer, runtimeEntriesPointer, difference)
	}

	// The comparison must be able to see a difference, or its silence above
	// means nothing: one bound changed in the appended list's copy only.
	t.Run("a difference in one list is reported", func(t *testing.T) {
		t.Parallel()
		var doc map[string]any
		if err := json.Unmarshal([]byte(AggregaConfigV1beta1), &doc); err != nil {
			t.Fatalf("decode the configuration schema: %v", err)
		}
		entries, ok := nodeAtPointer(doc, runtimeAppendEntriesPointer)
		if !ok {
			t.Fatalf("the configuration schema has no %s", runtimeAppendEntriesPointer)
		}
		timeout, ok := nodeAtPointer(entries, "#/properties/timeoutMs")
		if !ok {
			t.Fatalf("%s declares no timeoutMs", runtimeAppendEntriesPointer)
		}
		timeout.(map[string]any)["minimum"] = 2.0
		planted, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("encode the planted schema: %v", err)
		}
		difference, err := runtimeEntryShapesDiffer(string(planted))
		if err != nil {
			t.Fatal(err)
		}
		if want := "/properties/timeoutMs/minimum: 1 in plugins.runtime, 2 in plugins.runtime_append"; difference != want {
			t.Fatalf("a changed minimum in plugins.runtime_append's entries is reported as %q; want %q", difference, want)
		}
	})
}

// runtimeEntryShapesDiffer decodes a configuration schema and returns the first
// place, relative to the item schema, where the entries of plugins.runtime and
// of plugins.runtime_append differ, or the empty string when they are equal. A
// schema lacking either item schema is an error, so that a comparison that
// found nothing to compare cannot pass.
func runtimeEntryShapesDiffer(source string) (string, error) {
	var doc map[string]any
	if err := json.Unmarshal([]byte(source), &doc); err != nil {
		return "", fmt.Errorf("decode the configuration schema: %w", err)
	}
	runtime, ok := nodeAtPointer(doc, runtimeEntriesPointer)
	if !ok {
		return "", fmt.Errorf("the configuration schema has no %s", runtimeEntriesPointer)
	}
	appended, ok := nodeAtPointer(doc, runtimeAppendEntriesPointer)
	if !ok {
		return "", fmt.Errorf("the configuration schema has no %s", runtimeAppendEntriesPointer)
	}
	return firstDifference(runtime, appended, ""), nil
}

// nodeAtPointer returns the value a local JSON pointer names in doc.
func nodeAtPointer(doc any, pointer string) (any, bool) {
	node := doc
	for _, token := range strings.Split(strings.TrimPrefix(pointer, "#/"), "/") {
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		m, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		if node, ok = m[token]; !ok {
			return nil, false
		}
	}
	return node, true
}

// firstDifference returns where a and b first differ, in key order, as a
// pointer below at followed by the two values, or the empty string when they
// are equal.
func firstDifference(a, b any, at string) string {
	if reflect.DeepEqual(a, b) {
		return ""
	}
	am, aIsMap := a.(map[string]any)
	bm, bIsMap := b.(map[string]any)
	if aIsMap && bIsMap {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		names := make([]string, 0, len(keys))
		for k := range keys {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if d := firstDifference(am[k], bm[k], at+"/"+k); d != "" {
				return d
			}
		}
		return ""
	}
	al, aIsList := a.([]any)
	bl, bIsList := b.([]any)
	if aIsList && bIsList && len(al) == len(bl) {
		for i := range al {
			if d := firstDifference(al[i], bl[i], at+"/"+strconv.Itoa(i)); d != "" {
				return d
			}
		}
		return ""
	}
	return fmt.Sprintf("%s: %s in plugins.runtime, %s in plugins.runtime_append", at, render(a), render(b))
}

// render writes a schema value for a failure message; an absent value reads
// as such.
func render(v any) string {
	if v == nil {
		return "absent"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
