package jinn

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
)

func TestMultiReadImage(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	image := "<svg xmlns=\"http://www.w3.org/2000/svg\"></svg>"
	writeTestFile(t, dir, "image.svg", image)
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{map[string]interface{}{"path": "image.svg", "include_checksum": true}}))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 2 || result.Content[0].Type != "text" || result.Content[1].Type != "image" {
		t.Fatalf("blocks: %+v", result.Content)
	}
	var got multiReadResult
	if err := json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil {
		t.Fatal(err)
	}
	if got.Images["image.svg"] != "image/svg+xml" || len(got.Files) != 0 || len(got.Errors) != 0 || got.Checksums["image.svg"] != fmt.Sprintf("%x", sha256.Sum256([]byte(image))) {
		t.Fatalf("result: %+v", got)
	}
	if block := result.Content[1]; block.MimeType != "image/svg+xml" || block.Data != base64.StdEncoding.EncodeToString([]byte(image)) {
		t.Fatalf("image: %+v", block)
	}
}

func TestMultiReadImageMixedOrder(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "a.svg", "<svg>first</svg>")
	writeTestFile(t, dir, "b.svg", "<svg>second</svg>")
	writeTestFile(t, dir, "text.txt", "hello\n")
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{map[string]interface{}{"path": "b.svg"}, map[string]interface{}{"path": "text.txt"}, map[string]interface{}{"path": "a.svg"}}))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 3 || result.Content[0].Type != "text" || result.Content[1].Data != base64.StdEncoding.EncodeToString([]byte("<svg>second</svg>")) || result.Content[2].Data != base64.StdEncoding.EncodeToString([]byte("<svg>first</svg>")) {
		t.Fatalf("blocks: %+v", result.Content)
	}
	var got multiReadResult
	if err := json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Images) != 2 || len(got.Files) != 1 {
		t.Fatalf("result: %+v", got)
	}
}

func TestMultiReadImageUnchanged(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	image := "<svg>unchanged</svg>"
	writeTestFile(t, dir, "image.svg", image)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(image)))
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{map[string]interface{}{"path": "image.svg", "if_checksum": digest}}))
	if err != nil {
		t.Fatal(err)
	}
	var got multiReadResult
	if err := json.Unmarshal([]byte(result.Text), &got); err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 0 || got.Unchanged["image.svg"] != digest || len(got.Images) != 0 || len(got.Files) != 0 {
		t.Fatalf("result: %+v blocks: %+v", got, result.Content)
	}
}

func TestMultiReadImageNoImageCompatibility(t *testing.T) {
	t.Parallel()
	e, dir := testEngine(t)
	writeTestFile(t, dir, "a.txt", "alpha\n")
	result, _, err := e.Dispatch(context.Background(), "multi_read", args("files", []interface{}{map[string]interface{}{"path": "a.txt"}}))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Content) != 0 || result.Text != `{"files":{"a.txt":"1\talpha"}}` {
		t.Fatalf("result: %+v", result)
	}
}
