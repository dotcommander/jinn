package jinn

import (
	"encoding/json"
	"testing"
)

func TestSpanReadEditSchemaForms(t *testing.T) {
	t.Parallel()
	ref := `{"path":"a.txt","sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef","start_byte":0,"end_byte":4,"start_line":1,"end_line":1,"request_index":0}`
	for _, tc := range []struct {
		name  string
		tool  string
		args  string
		valid bool
	}{
		{"ranged read", "read_file", `{"path":"a.txt","ranges":[{"start_line":1,"end_line":2}],"include_span_refs":true}`, true},
		{"batch ranged read", "read_file", `{"files":[{"path":"a.txt","ranges":[{"start_line":1,"end_line":2}],"include_span_refs":true,"resume_byte":3}]}`, true},
		{"literal span edit", "edit_file", `{"target_ref":` + ref + `,"new_text":"x","position":"before","dry_run":true}`, true},
		{"copy span", "edit_file", `{"target_ref":` + ref + `,"source_ref":` + ref + `,"position":"after"}`, true},
		{"mixed legacy and span", "edit_file", `{"path":"a.txt","old_text":"old","target_ref":` + ref + `,"new_text":"new"}`, false},
		{"mixed literal and source", "edit_file", `{"target_ref":` + ref + `,"source_ref":` + ref + `,"new_text":"new"}`, false},
		{"missing replacement", "edit_file", `{"target_ref":` + ref + `}`, false},
		{"invalid position", "edit_file", `{"target_ref":` + ref + `,"new_text":"new","position":"around"}`, false},
		{"empty ranges", "read_file", `{"path":"a.txt","ranges":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var args map[string]interface{}
			if err := json.Unmarshal([]byte(tc.args), &args); err != nil {
				t.Fatal(err)
			}
			err := validateToolArgs(tc.tool, args)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, schema error=%v", tc.valid, err)
			}
		})
	}
}
