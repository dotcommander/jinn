package jinn

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"
)

// spanRef identifies source bytes. Offsets include the line terminator when present.
type spanRef struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	StartByte int64  `json:"start_byte"`
	EndByte   int64  `json:"end_byte"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
}

type selectionRef struct {
	spanRef
	RequestIndex int `json:"request_index"`
}

type readExcerpt struct {
	StartLine      int    `json:"start_line"`
	EndLine        int    `json:"end_line"`
	StartByte      int64  `json:"start_byte"`
	EndByte        int64  `json:"end_byte"`
	RequestIndexes []int  `json:"request_indexes"`
	Text           string `json:"text"`
}

type lineRange struct{ start, end int }

func rangeError(format string, args ...any) error {
	return &ErrWithSuggestion{Err: fmt.Errorf(format, args...), Code: ErrCodeInvalidArgs,
		Suggestion: "supply 1–20 inclusive ranges with positive start_line and end_line; use next_call for continuation"}
}

func parseLineRanges(args map[string]any) ([]lineRange, error) {
	raw, ok := args["ranges"].([]any)
	if !ok || len(raw) == 0 || len(raw) > 20 {
		return nil, rangeError("ranges requires 1–20 entries")
	}
	for _, key := range []string{"tail", "start_line", "end_line", "truncate"} {
		if _, set := args[key]; set {
			return nil, rangeError("ranges cannot be combined with %s", key)
		}
	}
	ranges := make([]lineRange, len(raw))
	for i, v := range raw {
		entry, _ := v.(map[string]any)
		r := lineRange{intArg(entry, "start_line", 0), intArg(entry, "end_line", 0)}
		if r.start < 1 || r.end < r.start {
			return nil, rangeError("invalid line bounds at ranges[%d]", i)
		}
		ranges[i] = r
	}
	return ranges, nil
}

func mergeLineRanges(ranges []lineRange) []lineRange {
	sorted := slices.Clone(ranges)
	slices.SortFunc(sorted, func(a, b lineRange) int { return a.start - b.start })
	merged := sorted[:0]
	for _, r := range sorted {
		n := len(merged)
		if n > 0 && r.start-1 <= merged[n-1].end {
			merged[n-1].end = max(merged[n-1].end, r.end)
		} else {
			merged = append(merged, r)
		}
	}
	return merged
}

// rangePage retains only the selected output and the requested boundary offsets.
// Once the page fills, scanning continues for EOF, checksum and line bounds.
type rangePage struct {
	excerpts           []readExcerpt
	offsets            map[int]int64
	total, shown, used int
	next               int64 // -1 means the selection was completely delivered
}

// The builder covers one contiguous excerpt. Disjoint groups share the same
// page-wide byte and line budgets.
type rangeCollector struct {
	rangePage
	chunk     strings.Builder
	byteLimit int
}

func (c *rangeCollector) flush() {
	if c.chunk.Len() > 0 {
		c.excerpts[len(c.excerpts)-1].Text = c.chunk.String()
		c.chunk.Reset()
	}
}

func (c *rangeCollector) appendFragment(line int, begin int64, fragment []byte) {
	newLine := len(c.excerpts) == 0 || c.excerpts[len(c.excerpts)-1].EndLine != line
	take := min(len(fragment), c.byteLimit-c.used)
	if newLine && c.shown == readTruncLines {
		take = 0
	}
	if take < len(fragment) {
		c.next = begin + int64(take)
	}
	if take == 0 {
		return
	}
	if c.chunk.Len() == 0 {
		c.excerpts = append(c.excerpts, readExcerpt{StartLine: line, StartByte: begin})
	}
	last := &c.excerpts[len(c.excerpts)-1]
	last.EndLine, last.EndByte = line, begin+int64(take)
	c.chunk.Write(fragment[:take])
	c.used += take
	if newLine {
		c.shown++
	}
}

// If the page boundary splits a UTF-8 character, deliver the entire character
// on the next page. The source cursor and reported bounds must move with it.
func (p *rangePage) finishText() error {
	for i := range p.excerpts {
		ex := &p.excerpts[i]
		if i == len(p.excerpts)-1 && ex.EndByte == p.next {
			p.trimIncompleteRune(i)
		}
		if !utf8.ValidString(ex.Text) {
			return rangeError("selected text is not valid UTF-8 or resume_byte splits a character")
		}
	}
	return nil
}

func (p *rangePage) trimIncompleteRune(index int) {
	ex := &p.excerpts[index]
	k := len(ex.Text) - 1
	for k > 0 && !utf8.RuneStart(ex.Text[k]) && len(ex.Text)-k < utf8.UTFMax {
		k--
	}
	if utf8.FullRuneInString(ex.Text[k:]) {
		return
	}
	trim := len(ex.Text) - k
	ex.Text = ex.Text[:k]
	ex.EndByte -= int64(trim)
	p.next = ex.EndByte
	p.used -= trim
	if k == 0 {
		p.excerpts = p.excerpts[:index]
		p.shown--
	} else if strings.HasSuffix(ex.Text, "\n") {
		ex.EndLine--
		p.shown--
	}
}

type rangeScanner struct {
	rangeCollector
	groups                 []lineRange
	resume, pos, lineStart int64
	line, group            int
}

func (s *rangeScanner) consume(fragment []byte) {
	if len(fragment) == 0 {
		return
	}
	if _, needed := s.offsets[s.line]; needed && s.pos == s.lineStart {
		s.offsets[s.line] = s.pos
	}
	s.total = s.line
	end := s.pos + int64(len(fragment))
	if s.group < len(s.groups) && s.line >= s.groups[s.group].start && end > s.resume && s.next < 0 {
		begin := max(s.pos, s.resume)
		s.appendFragment(s.line, begin, fragment[begin-s.pos:])
	}
	s.pos = end
	if fragment[len(fragment)-1] != '\n' {
		return
	}
	if s.group < len(s.groups) && s.line == s.groups[s.group].end {
		s.flush()
		s.group++
	}
	s.line++
	s.lineStart = s.pos
}

func scanRangePage(reader *bufio.Reader, ranges []lineRange, resume int64, byteLimit int) (*rangePage, error) {
	scanner := rangeScanner{
		rangeCollector: rangeCollector{rangePage: rangePage{excerpts: []readExcerpt{}, offsets: make(map[int]int64), next: -1}, byteLimit: byteLimit},
		groups:         mergeLineRanges(ranges), resume: resume, line: 1,
	}
	for _, r := range ranges {
		scanner.offsets[r.start] = 0
		if r.end <= maxFileSize {
			scanner.offsets[r.end+1] = 0
		}
	}
	for {
		fragment, err := reader.ReadSlice('\n')
		scanner.consume(fragment)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
	scanner.flush()
	scanner.offsets[scanner.total+1] = scanner.pos
	if resume > scanner.pos {
		return nil, rangeError("resume_byte %d exceeds file size %d", resume, scanner.pos)
	}
	if err := scanner.finishText(); err != nil {
		return nil, err
	}
	return &scanner.rangePage, nil
}

func (p *rangePage) result(args map[string]any, ranges []lineRange, rel, checksum string) (*readContentResult, error) {
	res := &readContentResult{Excerpts: p.excerpts, TotalLines: p.total, OutputLines: p.shown, Checksum: checksum}
	for i, r := range ranges {
		if r.start > max(1, p.total) {
			return nil, rangeError("ranges[%d] starts beyond %d lines", i, p.total)
		}
		p.annotateRange(res, r, i, rel)
		if p.total == 0 && rel != "" {
			res.Refs = append(res.Refs, selectionRef{spanRef{rel, checksum, 0, 0, 1, 1}, i})
		}
	}
	if p.next >= 0 {
		nextArgs := map[string]any{"path": args["path"], "ranges": args["ranges"], "resume_byte": p.next}
		for _, key := range []string{"include_checksum", "include_span_refs", "line_numbers"} {
			if v, ok := args[key]; ok {
				nextArgs[key] = v
			}
		}
		res.Truncated = true
		res.NextCall = &NextCall{Tool: "read_file", Arguments: nextArgs}
	}
	return res, nil
}

func (p *rangePage) annotateRange(res *readContentResult, r lineRange, index int, rel string) {
	endLine := min(r.end, p.total)
	start, end := p.offsets[r.start], p.offsets[endLine+1]
	for j := range res.Excerpts {
		ex := &res.Excerpts[j]
		if ex.StartByte >= end || start >= ex.EndByte {
			continue
		}
		ex.RequestIndexes = append(ex.RequestIndexes, index)
		if rel != "" && ex.StartByte <= start && end <= ex.EndByte {
			res.Refs = append(res.Refs, selectionRef{spanRef{rel, res.Checksum, start, end, r.start, endLine}, index})
		}
	}
}
