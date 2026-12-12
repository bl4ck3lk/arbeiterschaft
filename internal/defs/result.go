package defs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
)

// ValidateResult checks an agent's final text against its result_schema.
// It supports type, properties, required, items and enum, which is what agent
// definitions use. A definition without a schema returns text results as they are.
func ValidateResult(schema map[string]any, text string) error {
	if schema == nil {
		return nil
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(text)))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("the result is not valid JSON: %v", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("the result has extra text after the JSON value")
	}
	return check(schema, v, "result")
}

func check(schema map[string]any, v any, path string) error {
	if enum, ok := schema["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if sameJSON(e, v) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("%s is not one of the allowed values", path)
		}
	}
	t, _ := schema["type"].(string)
	switch t {
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", path)
		}
		if req, ok := schema["required"].([]any); ok {
			for _, r := range req {
				if _, present := obj[fmt.Sprint(r)]; !present {
					return fmt.Errorf("%s is missing %q", path, r)
				}
			}
		}
		props, _ := schema["properties"].(map[string]any)
		for k, sub := range props {
			if val, present := obj[k]; present {
				if ss, ok := sub.(map[string]any); ok {
					if err := check(ss, val, path+"."+k); err != nil {
						return err
					}
				}
			}
		}
	case "array":
		arr, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", path)
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for i, it := range arr {
				if err := check(items, it, fmt.Sprintf("%s[%d]", path, i)); err != nil {
					return err
				}
			}
		}
	case "string":
		if _, ok := v.(string); !ok {
			return fmt.Errorf("%s must be a string", path)
		}
	case "number", "integer":
		n, ok := v.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be a number", path)
		}
		if t == "integer" {
			// 3, 3.0 and 3e2 are all whole numbers in JSON.
			f, err := n.Float64()
			if err != nil || f != math.Trunc(f) || math.IsInf(f, 0) {
				return fmt.Errorf("%s must be an integer", path)
			}
		}
	case "null":
		if v != nil {
			return fmt.Errorf("%s must be null", path)
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("%s must be true or false", path)
		}
	}
	return nil
}

// sameJSON compares two decoded JSON values by type and structure. Numbers compare by value.
func sameJSON(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case string:
		y, ok := b.(string)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameJSON(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, present := y[k]
			if !present || !sameJSON(v, w) {
				return false
			}
		}
		return true
	}
	fa, oka := number(a)
	fb, okb := number(b)
	return oka && okb && fa == fb
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}
