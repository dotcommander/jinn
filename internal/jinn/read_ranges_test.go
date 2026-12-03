package jinn

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestRangedReadSinglePass(t *testing.T) {
	t.Parallel()
	const contents = "before\r\none\r\n\tπ\r\nthree\r\nskip\r\nlast"
	ranges := []lineRange{{6, 6}, {2, 3}, {2, 3}, {3, 4}}
	reader := strings.NewReader(contents)
	hash := sha256.New()
	page, err := scanRangePage(bufio.NewReader(io.TeeReader(reader, hash)), ranges, 0, readMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if reader.Len() != 0 || digest != fmt.Sprintf("%x", sha256.Sum256([]byte(contents))) {
		t.Fatal("scan did not consume exactly the full source")
	}
	res, err := page.result(nil, ranges, "sample", digest)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Excerpts) != 2 || !reflect.DeepEqual(res.Excerpts[0].RequestIndexes, []int{1, 2, 3}) || !reflect.DeepEqual(res.Excerpts[1].RequestIndexes, []int{0}) {
		t.Fatalf("excerpts %+v", res.Excerpts)
	}
	if len(res.Refs) != 4 {
		t.Fatalf("refs %+v", res.Refs)
	}
	for i, want := range []string{"last", "one\r\n\tπ\r\n", "one\r\n\tπ\r\n", "\tπ\r\nthree\r\n"} {
		ref := res.Refs[i]
		if ref.RequestIndex != i || contents[ref.StartByte:ref.EndByte] != want || ref.SHA256 != digest {
			t.Fatalf("ref %d: %+v", i, ref)
		}
	}
}

func TestRangedReadContinuation(t *testing.T) {
	t.Parallel()
	ranges := []lineRange{{1, 3}, {1, 1}, {3, 3}}
	first := "yes\n"
	body := first + strings.Repeat("x", readMaxBytes-len(first)-1) + "🙂\r\nend"
	var got strings.Builder
	var resume int64
	for pageNo := 0; pageNo < 2; pageNo++ {
		page, err := scanRangePage(bufio.NewReader(strings.NewReader(body)), ranges, resume, readMaxBytes)
		if err != nil {
			t.Fatal(err)
		}
		res, err := page.result(nil, ranges, "file", "sha")
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Excerpts) != 1 || len(res.Excerpts[0].Text) > readMaxBytes || len(res.Refs) != 1 || res.Refs[0].RequestIndex != pageNo+1 {
			t.Fatalf("page %d refs %+v", pageNo, res.Refs)
		}
		got.WriteString(res.Excerpts[0].Text)
		resume = page.next
		if pageNo == 0 && (resume != readMaxBytes-1 || res.NextCall == nil) {
			t.Fatalf("cursor %d", resume)
		}
	}
	if got.String() != body || resume != -1 {
		t.Fatal("continuation did not reproduce selected bytes")
	}
}

func TestRangedReadLineBudget(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("\n", readTruncLines+1)
	ranges := []lineRange{{1, readTruncLines + 1}}
	page, err := scanRangePage(bufio.NewReader(strings.NewReader(body)), ranges, 0, readMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if page.next != readTruncLines || page.excerpts[0].EndLine != readTruncLines {
		t.Fatalf("line budget, shown %d next %d", page.shown, page.next)
	}
}
