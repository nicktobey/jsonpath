// Copyright 2026 DoltHub, Inc.
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file or at
// https://opensource.org/licenses/MIT.

package jsonpath

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDoubleAsteriskLookup(t *testing.T) {
	tests := []struct {
		name     string
		doc      string
		path     string
		expected string // empty means ErrKeyError (no match)
	}{
		{
			name:     "root and nested objects",
			doc:      `{"a": 1, "b": {"a": 2}, "c": {"d": {"a": 3}}}`,
			path:     `$**.a`,
			expected: `[1, 2, 3]`,
		},
		{
			name:     "descends through arrays and objects",
			doc:      `[1, {"a": 2}, [3, {"a": 4}]]`,
			path:     `$**.a`,
			expected: `[2, 4]`,
		},
		{
			name:     "nested same key matches both outer and inner",
			doc:      `{"a": {"a": 1}}`,
			path:     `$**.a`,
			expected: `[{"a": 1}, 1]`,
		},
		{
			name:     "single match is wrapped in array",
			doc:      `{"x": {"a": 42}}`,
			path:     `$**.a`,
			expected: `[42]`,
		},
		{
			name:     "matched null value is preserved",
			doc:      `{"x": {"a": null}}`,
			path:     `$**.a`,
			expected: `[null]`,
		},
		{
			name:     "array values are not flattened by key suffix",
			doc:      `{"a": [1, 2], "b": {"a": [3, 4]}}`,
			path:     `$**.a`,
			expected: `[[1, 2], [3, 4]]`,
		},
		{
			name:     "array wildcard suffix flattens matched elements",
			doc:      `{"a": [1, 2], "b": {"a": [3, 4]}}`,
			path:     `$**.a[*]`,
			expected: `[1, 2, 3, 4]`,
		},
		{
			name:     "member wildcard suffix",
			doc:      `{"a": 1, "b": {"c": 2}}`,
			path:     `$**.*`,
			expected: `[1, {"c": 2}, 2]`,
		},
		{
			name:     "array wildcard suffix at root and nested",
			doc:      `{"a": [1, 2], "b": [[3], 4]}`,
			path:     `$**[*]`,
			expected: `[1, 2, [3], 4, 3]`,
		},
		{
			name:     "array index suffix",
			doc:      `[1, [2, 3], {"a": [4, 5]}]`,
			path:     `$**[0]`,
			expected: `[1, 2, 4]`,
		},
		{
			name:     "member prefix before double asterisk",
			doc:      `{"a": {"x": 1}, "b": {"x": 2, "c": {"x": 3}}}`,
			path:     `$.b**.x`,
			expected: `[2, 3]`,
		},
		{
			name:     "quoted escaped prefix before double asterisk",
			doc:      `{"b\n": {"x": 2, "c": {"x": 3}}, "other": {"x": 99}}`,
			path:     `$."b\u000A"**.x`,
			expected: `[2, 3]`,
		},
		{
			name:     "array index prefix before double asterisk",
			doc:      `[{"x": 1}, {"x": 2, "nested": {"x": 3}}]`,
			path:     `$[1]**.x`,
			expected: `[2, 3]`,
		},
		{
			name:     "array wildcard prefix before double asterisk with key suffix",
			doc:      `[{"x": {"a": 1}}, {"a": 2}]`,
			path:     `$[*]**.a`,
			expected: `[1, 2]`,
		},
		{
			name:     "array wildcard prefix before double asterisk with index suffix does not re-index selection",
			doc:      `[[10, 20], [30, 40]]`,
			path:     `$[*]**[0]`,
			expected: `[10, 30]`,
		},
		{
			name:     "quoted escaped suffix after double asterisk",
			doc:      `{"x": {"b\n": 1}, "y": {"b\n": 2}}`,
			path:     `$**."b\u000A"`,
			expected: `[1, 2]`,
		},
		{
			name:     "quoted literal asterisk prefix before double asterisk",
			doc:      `{"*": {"x": {"a": 1}, "y": {"a": 2}}, "other": {"a": 99}}`,
			path:     `$."*"**.a`,
			expected: `[1, 2]`,
		},
		{
			name:     "multiple double asterisks in one path",
			doc:      `{"a": {"b": 1, "c": {"b": 2}}, "d": {"a": {"x": {"b": 3}}}}`,
			path:     `$**.a**.b`,
			expected: `[1, 2, 3]`,
		},
		{
			name:     "multiple double asterisks deduplicate same target path",
			doc:      `{"a": {"a": {"b": 1}}}`,
			path:     `$**.a**.b`,
			expected: `[1]`,
		},
		{
			name:     "no match returns ErrKeyError",
			doc:      `{"a": 1, "b": {"c": 2}}`,
			path:     `$**.z`,
			expected: ``,
		},
		{
			name:     "quoted literal double asterisk key",
			doc:      `{"**": 7}`,
			path:     `$."**"`,
			expected: `7`,
		},
		{
			name:     "quoted literal triple asterisk key",
			doc:      `{"***": 8}`,
			path:     `$."***"`,
			expected: `8`,
		},
		{
			name:     "quoted literal double dot key",
			doc:      `{"a..b": 9}`,
			path:     `$."a..b"`,
			expected: `9`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc interface{}
			require.NoError(t, json.Unmarshal([]byte(tt.doc), &doc))

			got, err := JsonPathLookup(doc, tt.path)
			if tt.expected == "" {
				assert.Nil(t, got)
				assert.True(t, ErrKeyError.Is(err), "expected ErrKeyError, got %v", err)
				return
			}
			require.NoError(t, err)
			var expected interface{}
			require.NoError(t, json.Unmarshal([]byte(tt.expected), &expected))
			assert.Equal(t, expected, got)
		})
	}
}

func TestConsecutiveMemberWildcards(t *testing.T) {
	tests := []struct {
		name     string
		doc      string
		path     string
		expected string // empty means ErrKeyError
	}{
		{
			name:     "two-level member wildcard",
			doc:      `{"a": {"x": 1, "y": 2}, "b": {"z": 3}}`,
			path:     `$.*.*`,
			expected: `[1, 2, 3]`,
		},
		{
			name:     "two-level member wildcard skips arrays, scalars, and nulls",
			doc:      `{"a": [{"y": 99}], "b": {"x": 3}, "c": 5, "d": null}`,
			path:     `$.*.*`,
			expected: `[3]`,
		},
		{
			name:     "two-level member wildcard with no nested objects",
			doc:      `{"a": 1, "b": [2, 3]}`,
			path:     `$.*.*`,
			expected: ``,
		},
		{
			name:     "three-level member wildcard",
			doc:      `{"a": {"b": {"c": 1}}, "d": {"e": {"f": 2}}}`,
			path:     `$.*.*.*`,
			expected: `[1, 2]`,
		},
		{
			name:     "member wildcard followed by key",
			doc:      `{"x": {"a": 1}, "y": {"b": 2}, "z": {"a": 3}}`,
			path:     `$.*.a`,
			expected: `[1, 3]`,
		},
		{
			name:     "member wildcard followed by array index",
			doc:      `{"a": [10, 20], "b": [30, 40]}`,
			path:     `$.*[0]`,
			expected: `[10, 30]`,
		},
		{
			name:     "member wildcard on empty object returns ErrKeyError",
			doc:      `{}`,
			path:     `$.*`,
			expected: ``,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc interface{}
			require.NoError(t, json.Unmarshal([]byte(tt.doc), &doc))

			got, err := JsonPathLookup(doc, tt.path)
			if tt.expected == "" {
				assert.Nil(t, got)
				assert.True(t, ErrKeyError.Is(err), "expected ErrKeyError, got %v", err)
				return
			}
			require.NoError(t, err)
			var expected interface{}
			require.NoError(t, json.Unmarshal([]byte(tt.expected), &expected))
			assert.Equal(t, expected, got)
		})
	}

	t.Run("tokenize preserves consecutive member wildcards", func(t *testing.T) {
		toks, err := tokenize(`$.*.*`)
		require.NoError(t, err)
		assert.Equal(t, []string{"$", "*", "*"}, toks)

		toks, err = tokenize(`$.*.*.*`)
		require.NoError(t, err)
		assert.Equal(t, []string{"$", "*", "*", "*"}, toks)
	})
}

func TestInvalidWildcardAndDoubleDotPaths(t *testing.T) {
	invalidPaths := []struct {
		name string
		path string
	}{
		{"double dot at root", `$..author`},
		{"double dot after key", `$.store..price`},
		{"double dot with wildcard", `$..*`},
		{"quadruple dot", `$....author`},
		{"double dot before quoted key", `$.."b\u000A"`},
		{"double dot after quoted asterisk", `$."*"..a`},
		{"path ending in double asterisk at root", `$**`},
		{"path ending in double asterisk after key", `$.a**`},
		{"path ending in double asterisk after index", `$[0]**`},
		{"path ending in double asterisk after quoted key", `$."a"**`},
		{"triple asterisk at root", `$***`},
		{"triple asterisk with suffix", `$***.a`},
		{"triple asterisk after key", `$.a***.b`},
		{"member wildcard directly followed by double asterisk", `$.***.a`},
		{"quadruple asterisk", `$****.a`},
		{"double asterisk after dot", `$.**`},
		{"double asterisk after dot with suffix", `$.**.a`},
		{"double asterisk after member dot", `$.c.**`},
		{"double asterisk after member dot with suffix", `$.a.**.b`},
		{"missing dot or bracket after double asterisk", `$**a`},
		{"bare single asterisk at root", `$*`},
		{"bare single asterisk with suffix", `$*.a`},
		{"identifier immediately after member wildcard", `$.*foo`},
		{"single asterisk inside unquoted key", `$.a*b`},
		{"single asterisk after quoted member", `$."a"*`},
	}

	doc := map[string]interface{}{"a": 1}
	for _, tt := range invalidPaths {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Compile(tt.path)
			assert.Error(t, err, "expected Compile error for %q", tt.path)

			_, err = JsonPathLookup(doc, tt.path)
			assert.Error(t, err, "expected JsonPathLookup error for %q", tt.path)
		})
	}
}
