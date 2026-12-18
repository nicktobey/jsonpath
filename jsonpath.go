// Copyright 2015, 2021; oliver, DoltHub Authors
//
// Use of this source code is governed by an MIT-style
// license that can be found in the LICENSE file or at
// https://opensource.org/licenses/MIT.

package jsonpath

import (
	"bytes"
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	errKind "gopkg.in/src-d/go-errors.v1"
)

var ErrGetFromNullObj = errors.New("get attribute from null object")
var ErrKeyError = errKind.NewKind("key error: %s not found in object")

func JsonPathLookup(obj interface{}, jpath string) (interface{}, error) {
	c, err := Compile(jpath)
	if err != nil {
		return nil, err
	}
	return c.Lookup(obj)
}

type Compiled struct {
	path  string
	steps []step
}

type step struct {
	op   string
	key  string
	args interface{}
}

func MustCompile(jpath string) *Compiled {
	c, err := Compile(jpath)
	if err != nil {
		panic(err)
	}
	return c
}

func Compile(jpath string) (*Compiled, error) {
	tokens, err := tokenizeRaw(jpath)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("empty path")
	}
	if tokens[0].quoted || (tokens[0].value != "@" && tokens[0].value != "$") {
		return nil, fmt.Errorf("$ or @ should in front of path")
	}
	tokens = tokens[1:]
	res := Compiled{
		path:  jpath,
		steps: make([]step, len(tokens)),
	}
	for i, tok := range tokens {
		if tok.quoted {
			res.steps[i] = step{op: "key", key: tok.value}
			continue
		}
		op, key, args, err := parse_token(tok.value)
		if err != nil {
			return nil, err
		}
		res.steps[i] = step{op, key, args}
	}
	return &res, nil
}

func (c *Compiled) String() string {
	return fmt.Sprintf("Compiled lookup: %s", c.path)
}

func (c *Compiled) Lookup(obj interface{}) (interface{}, error) {
	if hasMulti, multiRecursive := c.hasMultiStep(); hasMulti {
		nodes, err := evalMulti([]evalNode{{val: obj}}, c.steps, obj, multiRecursive)
		if err != nil {
			return nil, err
		}
		if len(nodes) == 0 {
			return nil, ErrKeyError.New(c.path)
		}
		res := make([]interface{}, 0, len(nodes))
		if multiRecursive {
			seen := make(map[string]struct{}, len(nodes))
			for _, n := range nodes {
				if _, dup := seen[n.path]; dup {
					continue
				}
				seen[n.path] = struct{}{}
				res = append(res, n.val)
			}
		} else {
			for _, n := range nodes {
				res = append(res, n.val)
			}
		}
		return res, nil
	}

	var err error
	for _, s := range c.steps {
		// "key", "idx", "range", "filter", "scan"
		switch s.op {
		case "key":
			obj, err = get_key(obj, s.key)
			if err != nil {
				return nil, err
			}
		case "idx":
			if len(s.key) > 0 {
				// no key `$[0].test`
				obj, err = get_key(obj, s.key)
				if err != nil {
					return nil, err
				}
			}
			if obj == nil {
				return nil, nil
			}
			args, ok := s.args.([]int)
			if !ok {
				return nil, nil
			}
			argLen := len(args)
			switch {
			case argLen == 1:
				obj, err = get_idx(obj, args[0])
				if err != nil {
					return nil, err
				}
			case argLen > 1:
				res := make([]any, argLen)
				for i, x := range args {
					res[i], err = get_idx(obj, x)
					if err != nil {
						return nil, err
					}
				}
				obj = res
			default:
				return nil, fmt.Errorf("cannot index on empty slice")
			}
		case "range", "wildcard":
			if len(s.key) > 0 {
				// no key `$[:1].test`
				obj, err = get_key(obj, s.key)
				if err != nil {
					return nil, err
				}
			}
			// An array wildcard over an empty slice matches no value. Keep this
			// distinct from selecting an empty array or an explicit range.
			if s.op == "wildcard" {
				v := reflect.ValueOf(obj)
				if v.Kind() == reflect.Slice && v.Len() == 0 {
					return nil, ErrKeyError.New("[*]")
				}
			}
			if argsv, ok := s.args.([2]interface{}); ok == true {
				obj, err = get_range(obj, argsv[0], argsv[1])
				if err != nil {
					return nil, err
				}
			} else {
				return nil, fmt.Errorf("range args length should be 2")
			}
		case "filter":
			if len(s.key) > 0 {
				obj, err = get_key(obj, s.key)
				if err != nil {
					return nil, err
				}
			}
			obj, err = get_filtered(obj, obj, s.args.(string))
			if err != nil {
				return nil, err
			}
		case "scan":
			obj, err = get_scan(obj)
			if err != nil {
				return nil, err
			}
			if obj == nil {
				continue
			}
			// empty scan is NULL
			if len(obj.([]interface{})) == 0 {
				obj = nil
			}
		default:
			return nil, fmt.Errorf("unsupported jsonpath operation: %s", s.op)
		}
	}
	return obj, nil
}

type evalNode struct {
	val  interface{}
	path string
}

func (c *Compiled) hasMultiStep() (hasMulti bool, multiRecursive bool) {
	recursiveCount := 0
	for _, s := range c.steps {
		switch s.op {
		case "recursive":
			hasMulti = true
			recursiveCount++
		case "scan":
			hasMulti = true
		}
	}
	return hasMulti, recursiveCount > 1
}

func childKeyPath(parent, key string, track bool) string {
	if !track {
		return ""
	}
	return parent + "\xff" + key
}

func childIdxPath(parent string, idx int, track bool) string {
	if !track {
		return ""
	}
	return parent + "\xfe" + strconv.Itoa(idx)
}

func sortedMapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) < len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return keys
}

func sortReflectKeys(keys []reflect.Value) {
	sort.Slice(keys, func(i, j int) bool {
		ki, kj := keys[i].String(), keys[j].String()
		if len(ki) != len(kj) {
			return len(ki) < len(kj)
		}
		return ki < kj
	})
}

func getMapKey(obj interface{}, key string) (interface{}, bool) {
	if obj == nil {
		return nil, false
	}
	if jsonMap, ok := obj.(map[string]interface{}); ok {
		val, exists := jsonMap[key]
		return val, exists
	}
	rv := reflect.ValueOf(obj)
	if rv.Kind() != reflect.Map {
		return nil, false
	}
	for _, kv := range rv.MapKeys() {
		if kv.String() == key {
			return rv.MapIndex(kv).Interface(), true
		}
	}
	return nil, false
}

func walkDescendants(n evalNode, trackPath bool, visit func(evalNode)) {
	visit(n)
	if n.val == nil {
		return
	}
	switch reflect.TypeOf(n.val).Kind() {
	case reflect.Map:
		if jsonMap, ok := n.val.(map[string]interface{}); ok {
			for _, k := range sortedMapKeys(jsonMap) {
				walkDescendants(evalNode{
					val:  jsonMap[k],
					path: childKeyPath(n.path, k, trackPath),
				}, trackPath, visit)
			}
			return
		}
		rv := reflect.ValueOf(n.val)
		keys := rv.MapKeys()
		sortReflectKeys(keys)
		for _, kv := range keys {
			k := kv.String()
			walkDescendants(evalNode{
				val:  rv.MapIndex(kv).Interface(),
				path: childKeyPath(n.path, k, trackPath),
			}, trackPath, visit)
		}
	case reflect.Slice:
		rv := reflect.ValueOf(n.val)
		for i := 0; i < rv.Len(); i++ {
			walkDescendants(evalNode{
				val:  rv.Index(i).Interface(),
				path: childIdxPath(n.path, i, trackPath),
			}, trackPath, visit)
		}
	}
}

func evalMulti(nodes []evalNode, steps []step, root interface{}, trackPath bool) ([]evalNode, error) {
	if len(steps) == 0 || len(nodes) == 0 {
		return nodes, nil
	}
	s := steps[0]
	rest := steps[1:]

	switch s.op {
	case "key":
		var next []evalNode
		for _, n := range nodes {
			if val, ok := getMapKey(n.val, s.key); ok {
				next = append(next, evalNode{
					val:  val,
					path: childKeyPath(n.path, s.key, trackPath),
				})
			}
		}
		return evalMulti(next, rest, root, trackPath)

	case "scan":
		var next []evalNode
		for _, n := range nodes {
			if n.val == nil {
				continue
			}
			if jsonMap, ok := n.val.(map[string]interface{}); ok {
				for _, k := range sortedMapKeys(jsonMap) {
					next = append(next, evalNode{
						val:  jsonMap[k],
						path: childKeyPath(n.path, k, trackPath),
					})
				}
				continue
			}
			rv := reflect.ValueOf(n.val)
			if rv.Kind() != reflect.Map {
				continue
			}
			keys := rv.MapKeys()
			sortReflectKeys(keys)
			for _, kv := range keys {
				k := kv.String()
				next = append(next, evalNode{
					val:  rv.MapIndex(kv).Interface(),
					path: childKeyPath(n.path, k, trackPath),
				})
			}
		}
		return evalMulti(next, rest, root, trackPath)

	case "idx":
		args, ok := s.args.([]int)
		if !ok {
			return nil, nil
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("cannot index on empty slice")
		}
		var next []evalNode
		for _, n := range nodes {
			cur := n
			if len(s.key) > 0 {
				val, found := getMapKey(cur.val, s.key)
				if !found {
					continue
				}
				cur = evalNode{val: val, path: childKeyPath(cur.path, s.key, trackPath)}
			}
			if cur.val == nil {
				continue
			}
			rv := reflect.ValueOf(cur.val)
			if rv.Kind() != reflect.Slice {
				continue
			}
			length := rv.Len()
			for _, idx := range args {
				resolved := idx
				if resolved < 0 {
					resolved = length + resolved
				}
				if resolved < 0 || resolved >= length {
					continue
				}
				next = append(next, evalNode{
					val:  rv.Index(resolved).Interface(),
					path: childIdxPath(cur.path, resolved, trackPath),
				})
			}
		}
		return evalMulti(next, rest, root, trackPath)

	case "wildcard":
		var next []evalNode
		for _, n := range nodes {
			cur := n
			if len(s.key) > 0 {
				val, found := getMapKey(cur.val, s.key)
				if !found {
					continue
				}
				cur = evalNode{val: val, path: childKeyPath(cur.path, s.key, trackPath)}
			}
			if cur.val == nil {
				continue
			}
			rv := reflect.ValueOf(cur.val)
			if rv.Kind() != reflect.Slice {
				continue
			}
			for i := 0; i < rv.Len(); i++ {
				next = append(next, evalNode{
					val:  rv.Index(i).Interface(),
					path: childIdxPath(cur.path, i, trackPath),
				})
			}
		}
		return evalMulti(next, rest, root, trackPath)

	case "range":
		argsv, ok := s.args.([2]interface{})
		if !ok {
			return nil, fmt.Errorf("range args length should be 2")
		}
		var next []evalNode
		for _, n := range nodes {
			cur := n
			if len(s.key) > 0 {
				val, found := getMapKey(cur.val, s.key)
				if !found {
					continue
				}
				cur = evalNode{val: val, path: childKeyPath(cur.path, s.key, trackPath)}
			}
			if cur.val == nil {
				continue
			}
			sliced, err := get_range(cur.val, argsv[0], argsv[1])
			if err != nil {
				continue
			}
			rv := reflect.ValueOf(sliced)
			startIdx := 0
			if fv, ok := argsv[0].(int); ok {
				if fv < 0 {
					startIdx = reflect.ValueOf(cur.val).Len() + fv
				} else {
					startIdx = fv
				}
			}
			for i := 0; i < rv.Len(); i++ {
				next = append(next, evalNode{
					val:  rv.Index(i).Interface(),
					path: childIdxPath(cur.path, startIdx+i, trackPath),
				})
			}
		}
		return evalMulti(next, rest, root, trackPath)

	case "filter":
		var next []evalNode
		for _, n := range nodes {
			cur := n
			if len(s.key) > 0 {
				val, found := getMapKey(cur.val, s.key)
				if !found {
					continue
				}
				cur = evalNode{val: val, path: childKeyPath(cur.path, s.key, trackPath)}
			}
			if cur.val == nil {
				continue
			}
			filtered, err := get_filtered(cur.val, root, s.args.(string))
			if err != nil {
				continue
			}
			for i, elem := range filtered {
				next = append(next, evalNode{
					val:  elem,
					path: childIdxPath(cur.path, i, trackPath),
				})
			}
		}
		return evalMulti(next, rest, root, trackPath)

	case "recursive":
		var results []evalNode
		var evalErr error
		for _, n := range nodes {
			walkDescendants(n, trackPath, func(desc evalNode) {
				if evalErr != nil {
					return
				}
				matched, err := evalMulti([]evalNode{desc}, rest, root, trackPath)
				if err != nil {
					evalErr = err
					return
				}
				results = append(results, matched...)
			})
			if evalErr != nil {
				return nil, evalErr
			}
		}
		return results, nil

	default:
		return nil, fmt.Errorf("unsupported jsonpath operation: %s", s.op)
	}
}

type rawToken struct {
	value  string
	quoted bool
}

func tokenize(query string) ([]string, error) {
	raw, err := tokenizeRaw(query)
	if err != nil {
		return nil, err
	}
	tokens := make([]string, len(raw))
	for i, tok := range raw {
		tokens[i] = tok.value
	}
	return tokens, nil
}

func tokenizeRaw(query string) ([]rawToken, error) {
	tokens := []rawToken{}
	if len(query) == 0 {
		return tokens, nil
	}
	if query[0] != '$' && query[0] != '@' {
		return nil, fmt.Errorf("should start with '$'")
	}
	tokens = append(tokens, rawToken{value: query[:1]})

	var tokenBuf []byte
	inBracket := false

	for i := 1; i < len(query); i++ {
		c := query[i]

		if inBracket {
			tokenBuf = append(tokenBuf, c)
			if c == ']' && !bytes.HasSuffix(tokenBuf, []byte("\\]")) {
				tok := tokenBuf
				if tok[0] == '.' {
					tok = tok[1:]
				}
				tokens = append(tokens, rawToken{value: string(tok)})
				tokenBuf = tokenBuf[:0]
				inBracket = false
			}
			continue
		}

		if c == '"' {
			if len(tokenBuf) != 1 || tokenBuf[0] != '.' {
				return nil, fmt.Errorf("unexpected '\"' in path")
			}
			start := i + 1
			j := start
			for j < len(query) && query[j] != '"' {
				if query[j] == '\\' {
					j++
					if j >= len(query) {
						return nil, fmt.Errorf("unterminated quoted member name")
					}
				}
				j++
			}
			if j >= len(query) {
				return nil, fmt.Errorf("unterminated quoted member name")
			}
			unescaped, err := UnescapeMemberName(query[start:j])
			if err != nil {
				return nil, err
			}
			if j+1 < len(query) {
				next := query[j+1]
				if next != '.' && next != '[' && !(next == '*' && j+2 < len(query) && query[j+2] == '*') {
					return nil, fmt.Errorf("unexpected character %q after quoted member name", next)
				}
			}
			tokens = append(tokens, rawToken{value: unescaped, quoted: true})
			tokenBuf = tokenBuf[:0]
			i = j
			continue
		}

		if c == '*' {
			if len(tokenBuf) == 1 && tokenBuf[0] == '.' {
				// Member wildcard '.*': cannot be followed by another '*' ($.** or $.***).
				if i+1 < len(query) && query[i+1] == '*' {
					if i+2 < len(query) && query[i+2] == '*' {
						return nil, fmt.Errorf("path may not contain '***'")
					}
					return nil, fmt.Errorf("unexpected '**' after '.'")
				}
				if i+1 < len(query) && query[i+1] != '.' && query[i+1] != '[' {
					return nil, fmt.Errorf("unexpected character %q after '*'", query[i+1])
				}
				tokens = append(tokens, rawToken{value: "*"})
				tokenBuf = tokenBuf[:0]
				continue
			}

			// Otherwise '*' is only valid as the '**' recursive wildcard leg.
			if i+1 >= len(query) || query[i+1] != '*' {
				return nil, fmt.Errorf("unexpected '*' in path")
			}
			if i+2 < len(query) && query[i+2] == '*' {
				return nil, fmt.Errorf("path may not contain '***'")
			}
			if i+2 >= len(query) {
				return nil, fmt.Errorf("path may not end in '**'")
			}
			if query[i+2] != '.' && query[i+2] != '[' {
				return nil, fmt.Errorf("expected '.' or '[' after '**'")
			}
			if len(tokenBuf) > 0 {
				tok := tokenBuf
				if tok[0] == '.' {
					tok = tok[1:]
				}
				tokens = append(tokens, rawToken{value: string(tok)})
				tokenBuf = tokenBuf[:0]
			}
			tokens = append(tokens, rawToken{value: "**"})
			i++ // consume second '*'
			continue
		}

		tokenBuf = append(tokenBuf, c)
		if len(tokenBuf) == 1 && tokenBuf[0] == '.' {
			continue
		} else if len(tokenBuf) == 2 && tokenBuf[0] == '.' && tokenBuf[1] == '.' {
			return nil, fmt.Errorf("unexpected '..' in path")
		} else if c == '[' {
			inBracket = true
			continue
		} else if c == '.' {
			tok := tokenBuf[:len(tokenBuf)-1]
			if len(tok) > 0 && tok[0] == '.' {
				tok = tok[1:]
			}
			tokens = append(tokens, rawToken{value: string(tok)})
			tokenBuf = tokenBuf[:1]
			tokenBuf[0] = '.'
			continue
		}
	}

	if len(tokenBuf) > 0 {
		tok := tokenBuf
		if tok[0] == '.' {
			tok = tok[1:]
		}
		tokens = append(tokens, rawToken{value: string(tok)})
	}
	return tokens, nil
}

/*
op: "root", "key", "idx", "range", "filter", "scan", "recursive"
*/
func parse_token(token string) (op string, key string, args interface{}, err error) {
	if token == "$" {
		return "root", "$", nil, nil
	}
	if token == "*" {
		return "scan", "*", nil, nil
	}
	if token == "**" {
		return "recursive", "**", nil, nil
	}

	bracket_idx := strings.Index(token, "[")
	if bracket_idx < 0 {
		return "key", token, nil, nil
	} else {
		key = token[:bracket_idx]
		tail := token[bracket_idx:]
		if len(tail) < 3 {
			err = fmt.Errorf("len(tail) should >=3, %v", tail)
			return
		}
		tail = tail[1 : len(tail)-1]

		//fmt.Println(key, tail)
		if strings.Contains(tail, "?") {
			// filter -------------------------------------------------
			op = "filter"
			if strings.HasPrefix(tail, "?(") && strings.HasSuffix(tail, ")") {
				args = strings.Trim(tail[2:len(tail)-1], " ")
			}
			return
		} else if strings.Contains(tail, ":") {
			// range ----------------------------------------------
			op = "range"
			tails := strings.Split(tail, ":")
			if len(tails) != 2 {
				err = fmt.Errorf("only support one range(from, to): %v", tails)
				return
			}
			var frm interface{}
			var to interface{}
			if frm, err = strconv.Atoi(strings.Trim(tails[0], " ")); err != nil {
				if strings.Trim(tails[0], " ") == "" {
					err = nil
				}
				frm = nil
			}
			if to, err = strconv.Atoi(strings.Trim(tails[1], " ")); err != nil {
				if strings.Trim(tails[1], " ") == "" {
					err = nil
				}
				to = nil
			}
			args = [2]interface{}{frm, to}
			return
		} else if tail == "*" {
			op = "wildcard"
			args = [2]interface{}{nil, nil}
			return
		} else {
			// idx ------------------------------------------------
			op = "idx"
			res := []int{}
			for _, x := range strings.Split(tail, ",") {
				if i, err := strconv.Atoi(strings.Trim(x, " ")); err == nil {
					res = append(res, i)
				} else {
					return "", "", nil, err
				}
			}
			args = res
		}
	}
	return op, key, args, nil
}

func filter_get_from_explicit_path(obj interface{}, path string) (interface{}, error) {
	steps, err := tokenizeRaw(path)
	//fmt.Println("f: steps: ", steps, err)
	//fmt.Println(path, steps)
	if err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("empty path")
	}
	if steps[0].quoted || (steps[0].value != "@" && steps[0].value != "$") {
		return nil, fmt.Errorf("$ or @ should in front of path")
	}
	steps = steps[1:]
	xobj := obj
	//fmt.Println("f: xobj", xobj)
	for _, s := range steps {
		var op, key string
		var args interface{}
		if s.quoted {
			op = "key"
			key = s.value
		} else {
			op, key, args, err = parse_token(s.value)
			if err != nil {
				return nil, err
			}
		}
		// "key", "idx"
		switch op {
		case "key":
			xobj, err = get_key(xobj, key)
			if err != nil {
				return nil, err
			}
		case "idx":
			if len(args.([]int)) != 1 {
				return nil, fmt.Errorf("don't support multiple index in filter")
			}
			if len(key) > 0 {
				xobj, err = get_key(xobj, key)
				if err != nil {
					return nil, err
				}
			}
			xobj, err = get_idx(xobj, args.([]int)[0])
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported jsonpath operation %s in filter", op)
		}
	}
	return xobj, nil
}

func get_key(obj interface{}, key string) (interface{}, error) {
	if reflect.TypeOf(obj) == nil {
		return nil, ErrGetFromNullObj
	}
	switch reflect.TypeOf(obj).Kind() {
	case reflect.Map:
		// if obj came from stdlib json, its highly likely to be a map[string]interface{}
		// in which case we can save having to iterate the map keys to work out if the
		// key exists
		if jsonMap, ok := obj.(map[string]interface{}); ok {
			val, exists := jsonMap[key]
			if !exists {
				return nil, ErrKeyError.New(key)
			}
			return val, nil
		}
		for _, kv := range reflect.ValueOf(obj).MapKeys() {
			//fmt.Println(kv.String())
			if kv.String() == key {
				return reflect.ValueOf(obj).MapIndex(kv).Interface(), nil
			}
		}
		return nil, ErrKeyError.New(key)
	case reflect.Slice:
		// slice we should get from all objects in it.
		res := []interface{}{}
		for i := 0; i < reflect.ValueOf(obj).Len(); i++ {
			tmp, _ := get_idx(obj, i)
			if v, err := get_key(tmp, key); err == nil {
				res = append(res, v)
			}
		}
		// No successful property lookup is a missing key, not a matched
		// empty array. Values such as null and [] still count as matches.
		if len(res) == 0 {
			return nil, ErrKeyError.New(key)
		}
		return res, nil
	default:
		return nil, fmt.Errorf("object is not map")
	}
}

func get_idx(obj interface{}, idx int) (interface{}, error) {
	switch reflect.TypeOf(obj).Kind() {
	case reflect.Slice:
		length := reflect.ValueOf(obj).Len()
		if idx >= 0 {
			if idx >= length {
				return nil, fmt.Errorf("index out of range: len: %v, idx: %v", length, idx)
			}
			return reflect.ValueOf(obj).Index(idx).Interface(), nil
		} else {
			// < 0
			_idx := length + idx
			if _idx < 0 {
				return nil, fmt.Errorf("index out of range: len: %v, idx: %v", length, idx)
			}
			return reflect.ValueOf(obj).Index(_idx).Interface(), nil
		}
	default:
		return nil, fmt.Errorf("object is not Slice")
	}
}

func get_range(obj, frm, to interface{}) (interface{}, error) {
	typeOfObj := reflect.TypeOf(obj)
	if typeOfObj == nil {
		return nil, ErrGetFromNullObj
	}
	switch typeOfObj.Kind() {
	case reflect.Slice:
		length := reflect.ValueOf(obj).Len()
		_frm := 0
		_to := length
		if frm == nil {
			frm = 0
		}
		if to == nil {
			to = length - 1
		}
		if fv, ok := frm.(int); ok == true {
			if fv < 0 {
				_frm = length + fv
			} else {
				_frm = fv
			}
		}
		if tv, ok := to.(int); ok == true {
			if tv < 0 {
				_to = length + tv + 1
			} else {
				_to = tv + 1
			}
		}
		if _frm < 0 || _frm >= length {
			return nil, fmt.Errorf("index [from] out of range: len: %v, from: %v", length, frm)
		}
		if _to < 0 || _to > length {
			return nil, fmt.Errorf("index [to] out of range: len: %v, to: %v", length, to)
		}
		//fmt.Println("_frm, _to: ", _frm, _to)
		res_v := reflect.ValueOf(obj).Slice(_frm, _to)
		return res_v.Interface(), nil
	default:
		return nil, fmt.Errorf("object is not Slice")
	}
}

func regFilterCompile(rule string) (*regexp.Regexp, error) {
	runes := []rune(rule)
	if len(runes) <= 2 {
		return nil, errors.New("empty rule")
	}

	if runes[0] != '/' || runes[len(runes)-1] != '/' {
		return nil, errors.New("invalid syntax. should be in `/pattern/` form")
	}
	runes = runes[1 : len(runes)-1]
	return regexp.Compile(string(runes))
}

func get_filtered(obj, root interface{}, filter string) ([]interface{}, error) {
	lp, op, rp, err := parse_filter(filter)
	if err != nil {
		return nil, err
	}

	res := []interface{}{}

	switch reflect.TypeOf(obj).Kind() {
	case reflect.Slice:
		if op == "=~" {
			// regexp
			pat, err := regFilterCompile(rp)
			if err != nil {
				return nil, err
			}

			for i := 0; i < reflect.ValueOf(obj).Len(); i++ {
				tmp := reflect.ValueOf(obj).Index(i).Interface()
				ok, err := eval_reg_filter(tmp, root, lp, pat)
				if err != nil {
					return nil, err
				}
				if ok == true {
					res = append(res, tmp)
				}
			}
		} else {
			for i := 0; i < reflect.ValueOf(obj).Len(); i++ {
				tmp := reflect.ValueOf(obj).Index(i).Interface()
				ok, err := eval_filter(tmp, root, lp, op, rp)
				if err != nil {
					return nil, err
				}
				if ok == true {
					res = append(res, tmp)
				}
			}
		}
		return res, nil
	case reflect.Map:
		if op == "=~" {
			// regexp
			pat, err := regFilterCompile(rp)
			if err != nil {
				return nil, err
			}

			for _, kv := range reflect.ValueOf(obj).MapKeys() {
				tmp := reflect.ValueOf(obj).MapIndex(kv).Interface()
				ok, err := eval_reg_filter(tmp, root, lp, pat)
				if err != nil {
					return nil, err
				}
				if ok == true {
					res = append(res, tmp)
				}
			}
		} else {
			for _, kv := range reflect.ValueOf(obj).MapKeys() {
				tmp := reflect.ValueOf(obj).MapIndex(kv).Interface()
				ok, err := eval_filter(tmp, root, lp, op, rp)
				if err != nil {
					return nil, err
				}
				if ok == true {
					res = append(res, tmp)
				}
			}
		}
	default:
		return nil, fmt.Errorf("don't support filter on this type: %v", reflect.TypeOf(obj).Kind())
	}

	return res, nil
}

func get_scan(obj interface{}) (interface{}, error) {
	if reflect.TypeOf(obj) == nil {
		return nil, nil
	}
	switch reflect.TypeOf(obj).Kind() {
	case reflect.Map:
		// iterate over keys in sorted by length, then alphabetically
		var res []interface{}
		if jsonMap, ok := obj.(map[string]interface{}); ok {
			var sortedKeys []string
			for k := range jsonMap {
				sortedKeys = append(sortedKeys, k)
			}
			sort.Slice(sortedKeys, func(i, j int) bool {
				if len(sortedKeys[i]) != len(sortedKeys[j]) {
					return len(sortedKeys[i]) < len(sortedKeys[j])
				}
				return sortedKeys[i] < sortedKeys[j]
			})
			for _, k := range sortedKeys {
				res = append(res, jsonMap[k])
			}
			return res, nil
		}
		keys := reflect.ValueOf(obj).MapKeys()
		sort.Slice(keys, func(i, j int) bool {
			ki, kj := keys[i].String(), keys[j].String()
			if len(ki) != len(kj) {
				return len(ki) < len(kj)
			}
			return ki < kj
		})
		for _, k := range keys {
			res = append(res, reflect.ValueOf(obj).MapIndex(k).Interface())
		}
		return res, nil
	case reflect.Slice:
		// slice we should get from all objects in it.
		var res []interface{}
		for i := 0; i < reflect.ValueOf(obj).Len(); i++ {
			tmp := reflect.ValueOf(obj).Index(i).Interface()
			newObj, err := get_scan(tmp)
			if err != nil {
				return nil, err
			}
			res = append(res, newObj.([]interface{})...)
		}
		return res, nil
	default:
		return nil, fmt.Errorf("object is not scannable: %v", reflect.TypeOf(obj).Kind())
	}
}

// @.isbn                 => @.isbn, exists, nil
// @.price < 10           => @.price, <, 10
// @.price <= $.expensive => @.price, <=, $.expensive
// @.author =~ /.*REES/i  => @.author, match, /.*REES/i

func parse_filter(filter string) (lp string, op string, rp string, err error) {
	tmp := ""

	stage := 0
	str_embrace := false
	for idx, c := range filter {
		switch c {
		case '\'':
			if str_embrace == false {
				str_embrace = true
			} else {
				switch stage {
				case 0:
					lp = tmp
				case 1:
					op = tmp
				case 2:
					rp = tmp
				}
				tmp = ""
			}
		case ' ':
			if str_embrace == true {
				tmp += string(c)
				continue
			}
			switch stage {
			case 0:
				lp = tmp
			case 1:
				op = tmp
			case 2:
				rp = tmp
			}
			tmp = ""

			stage += 1
			if stage > 2 {
				return "", "", "", errors.New(fmt.Sprintf("invalid char at %d: `%c`", idx, c))
			}
		default:
			tmp += string(c)
		}
	}
	if tmp != "" {
		switch stage {
		case 0:
			lp = tmp
			op = "exists"
		case 1:
			op = tmp
		case 2:
			rp = tmp
		}
		tmp = ""
	}
	return lp, op, rp, err
}

func parse_filter_v1(filter string) (lp string, op string, rp string, err error) {
	tmp := ""
	istoken := false
	for _, c := range filter {
		if istoken == false && c != ' ' {
			istoken = true
		}
		if istoken == true && c == ' ' {
			istoken = false
		}
		if istoken == true {
			tmp += string(c)
		}
		if istoken == false && tmp != "" {
			if lp == "" {
				lp = tmp[:]
				tmp = ""
			} else if op == "" {
				op = tmp[:]
				tmp = ""
			} else if rp == "" {
				rp = tmp[:]
				tmp = ""
			}
		}
	}
	if tmp != "" && lp == "" && op == "" && rp == "" {
		lp = tmp[:]
		op = "exists"
		rp = ""
		err = nil
		return
	} else if tmp != "" && rp == "" {
		rp = tmp[:]
		tmp = ""
	}
	return lp, op, rp, err
}

func eval_reg_filter(obj, root interface{}, lp string, pat *regexp.Regexp) (res bool, err error) {
	if pat == nil {
		return false, errors.New("nil pat")
	}
	lp_v, err := get_lp_v(obj, root, lp)
	if err != nil {
		return false, err
	}
	switch v := lp_v.(type) {
	case string:
		return pat.MatchString(v), nil
	default:
		return false, errors.New("only string can match with regular expression")
	}
}

func get_lp_v(obj, root interface{}, lp string) (interface{}, error) {
	var lp_v interface{}
	if strings.HasPrefix(lp, "@.") {
		return filter_get_from_explicit_path(obj, lp)
	} else if strings.HasPrefix(lp, "$.") {
		return filter_get_from_explicit_path(root, lp)
	} else {
		lp_v = lp
	}
	return lp_v, nil
}

func eval_filter(obj, root interface{}, lp, op, rp string) (res bool, err error) {
	lp_v, err := get_lp_v(obj, root, lp)

	if op == "exists" {
		return lp_v != nil, nil
	} else if op == "=~" {
		return false, fmt.Errorf("not implemented yet")
	} else {
		var rp_v interface{}
		if strings.HasPrefix(rp, "@.") {
			rp_v, err = filter_get_from_explicit_path(obj, rp)
		} else if strings.HasPrefix(rp, "$.") {
			rp_v, err = filter_get_from_explicit_path(root, rp)
		} else {
			rp_v = rp
		}
		//fmt.Printf("lp_v: %v, rp_v: %v\n", lp_v, rp_v)
		return cmp_any(lp_v, rp_v, op)
	}
}

func isNumber(o interface{}) bool {
	switch v := o.(type) {
	case int, int8, int16, int32, int64:
		return true
	case uint, uint8, uint16, uint32, uint64:
		return true
	case float32, float64:
		return true
	case string:
		_, err := strconv.ParseFloat(v, 64)
		if err == nil {
			return true
		} else {
			return false
		}
	}
	return false
}

func cmp_any(obj1, obj2 interface{}, op string) (bool, error) {
	switch op {
	case "<", "<=", "==", ">=", ">":
	default:
		return false, fmt.Errorf("op should only be <, <=, ==, >= and >")
	}

	var exp string
	if isNumber(obj1) && isNumber(obj2) {
		exp = fmt.Sprintf(`%v %s %v`, obj1, op, obj2)
	} else {
		exp = fmt.Sprintf(`"%v" %s "%v"`, obj1, op, obj2)
	}
	//fmt.Println("exp: ", exp)
	fset := token.NewFileSet()
	res, err := types.Eval(fset, nil, 0, exp)
	if err != nil {
		return false, err
	}
	if res.IsValue() == false || (res.Value.String() != "false" && res.Value.String() != "true") {
		return false, fmt.Errorf("result should only be true or false")
	}
	if res.Value.String() == "true" {
		return true, nil
	}

	return false, nil
}
