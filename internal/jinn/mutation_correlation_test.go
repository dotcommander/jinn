package jinn

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func correlatedRequest(t *testing.T, args string) Request {
	t.Helper()
	hash := sha256.Sum256([]byte(args))
	wire := `{"tool":"multi_edit","request_id":"attempt-1","mutation_correlation":{"version":1,"request_id":"attempt-1","args_sha256":"` + hex.EncodeToString(hash[:]) + `"},"args":` + args + `}`
	var req Request
	if err := json.Unmarshal([]byte(wire), &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func TestMutationCorrelationPreparedBeforePublication(t *testing.T) {
	e, dir := historyEngine(t)
	for _, path := range []string{"b.txt", "a.txt"} {
		writeTestFile(t, dir, path, "alpha beta\n")
	}
	args := `{"edits":[{"path":"b.txt","old_text":"alpha","new_text":"first","if_checksum":"` + sha256HexBytes([]byte("alpha beta\n")) + `"},{"path":"a.txt","old_text":"alpha","new_text":"second","if_checksum":"` + sha256HexBytes([]byte("alpha beta\n")) + `"},{"path":"./b.txt","old_text":"beta","new_text":"last","if_checksum":"` + sha256HexBytes([]byte("alpha beta\n")) + `"}]}`
	req := correlatedRequest(t, args)
	prepared := 0
	e.snapshotPreparedHook = func() {
		prepared++
		hf, err := e.loadHistory()
		if err != nil {
			t.Fatal(err)
		}
		ent := hf.Entries[len(hf.Entries)-1]
		c := ent.MutationCorrelation
		if ent.State != historyStatePrepared || c == nil {
			t.Fatalf("missing durable prepared correlation: %+v", ent)
		}
		if c.Version != 1 || c.RequestID != req.RequestID || c.ArgsSHA256 != req.MutationCorrelation.ArgsSHA256 || c.Workspace != dir || !reflect.DeepEqual(c.Targets, []string{"b.txt", "a.txt"}) {
			t.Fatalf("incorrect correlation: %+v", c)
		}
		content, err := os.ReadFile(filepath.Join(dir, ent.Target))
		if err != nil || string(content) != "alpha beta\n" {
			t.Fatalf("publication preceded history: %q %v", content, err)
		}
	}
	if _, _, err := e.DispatchRequest(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if prepared != 2 {
		t.Fatalf("prepared %d target records", prepared)
	}
	hf, err := e.loadHistoryLocked()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range hf.Entries {
		if entry.State != historyStateCommitted || entry.MutationCorrelation == nil {
			t.Fatalf("missing committed correlation: %+v", entry)
		}
	}
}

func TestMutationCorrelationRejectsMismatchWithoutPublication(t *testing.T) {
	for _, scenario := range []string{"digest", "request_id", "version", "workspace", "targets", "changed_args", "tool"} {
		t.Run(scenario, func(t *testing.T) {
			e, dir := historyEngine(t)
			writeTestFile(t, dir, "a.txt", "alpha")
			req := correlatedRequest(t, `{"edits":[{"path":"a.txt","old_text":"alpha","new_text":"new"}]}`)
			switch scenario {
			case "digest":
				req.MutationCorrelation.ArgsSHA256 = strings.Repeat("0", 64)
			case "request_id":
				req.RequestID = "different"
			case "version":
				req.MutationCorrelation.Version = 2
			case "workspace":
				req.MutationCorrelation.Workspace = dir
			case "targets":
				req.MutationCorrelation.Targets = []string{"a.txt"}
			case "changed_args":
				req.Args["dry_run"] = true
			case "tool":
				req.Tool = "list_dir"
			}
			if _, _, err := e.DispatchRequest(t.Context(), req); err == nil {
				t.Fatal("accepted invalid correlation")
			}
			got, err := os.ReadFile(filepath.Join(dir, "a.txt"))
			if err != nil || string(got) != "alpha" {
				t.Fatalf("destination changed: %q %v", got, err)
			}
			hf, err := e.loadHistoryLocked()
			if err != nil || len(hf.Entries) != 0 {
				t.Fatalf("unexpected history: %+v %v", hf, err)
			}
		})
	}
}

func TestMutationCorrelationRequestReuseAndStructCaller(t *testing.T) {
	req := correlatedRequest(t, `{ "edits" : [] }`)
	if _, err := validateMutationCorrelation(req); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"tool":"list_dir","args":{}}`), &req); err != nil {
		t.Fatal(err)
	}
	if req.MutationCorrelation != nil || req.RequestID != "" {
		t.Fatalf("stale receiver: %+v", req)
	}
	req = Request{Tool: "multi_edit", RequestID: "struct", Args: map[string]interface{}{"edits": []interface{}{}}}
	raw, err := json.Marshal(req.Args)
	if err != nil {
		t.Fatal(err)
	}
	req.MutationCorrelation = &MutationCorrelation{Version: 1, RequestID: "struct", ArgsSHA256: sha256HexBytes(raw)}
	if _, err := validateMutationCorrelation(req); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"bad":true}`), &req); err == nil {
		t.Fatal("expected decoding failure")
	}
	if req.MutationCorrelation != nil || len(req.rawArgs) != 0 {
		t.Fatal("failed decode retained previous correlation")
	}
}

func TestMutationCorrelationFailedDecodeClearsReceiver(t *testing.T) {
	req := correlatedRequest(t, `{"edits":[]}`)
	if err := json.Unmarshal([]byte(`{"tool":"multi_edit","request_id":"new","mutation_correlation":{"version":1,"request_id":"new","args_sha256":"bad"},"args":[]}`), &req); err == nil {
		t.Fatal("expected invalid args")
	}
	if req.MutationCorrelation != nil || len(req.rawArgs) != 0 || req.RequestID != "" {
		t.Fatal("failed args decode retained partial request")
	}
}
