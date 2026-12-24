package mitma

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"unicode/utf8"
)

const maxLineBytes = 64 << 10

// formatError reports a body that does not match the documented file format. Its message
// never contains upstream data.
type formatError struct{ msg string }

func (e *formatError) Error() string { return e.msg }

func formatErrorf(format string, args ...any) error {
	return &formatError{msg: fmt.Sprintf(format, args...)}
}

// scanPipeCSV reads pipe-delimited text line by line. It requires the exact header, a
// constant field count, valid UTF-8, and at least one data row. The fields passed to row
// are only valid during the call.
func scanPipeCSV(ctx context.Context, r io.Reader, header string, row func(fields [][]byte) error) error {
	br := bufio.NewReaderSize(r, maxLineBytes)
	fields := make([][]byte, 0, 8)
	want := bytes.Count([]byte(header), []byte("|")) + 1
	rows := 0
	for n := 1; ; n++ {
		line, err := br.ReadSlice('\n')
		atEOF := errors.Is(err, io.EOF)
		if errors.Is(err, bufio.ErrBufferFull) {
			return formatErrorf("line %d is too long", n)
		}
		if err != nil && !atEOF {
			return err
		}
		if n&0xfff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		switch {
		case !utf8.Valid(line):
			return formatErrorf("line %d is not valid UTF-8", n)
		case n == 1:
			if string(bytes.TrimPrefix(line, []byte("\ufeff"))) != header {
				return formatErrorf("unexpected column header")
			}
		case len(line) > 0:
			fields = fields[:0]
			for rest, more := line, true; more; {
				var f []byte
				f, rest, more = bytes.Cut(rest, []byte("|"))
				fields = append(fields, f)
			}
			if len(fields) != want {
				return formatErrorf("line %d has %d fields, want %d", n, len(fields), want)
			}
			if err := row(fields); err != nil {
				return err
			}
			rows++
		case !atEOF:
			return formatErrorf("line %d is empty", n)
		}
		if atEOF {
			if rows == 0 {
				return formatErrorf("no data rows")
			}
			return nil
		}
	}
}

func isMissing(cell []byte) bool { return len(cell) == 0 || string(cell) == "NA" }

// optionalText keeps a cell verbatim, or returns nil for "NA" and blank cells.
func optionalText(cell []byte) *string {
	if isMissing(cell) {
		return nil
	}
	s := string(cell)
	return &s
}

// maxCellValue is far above any real count or distance. It keeps every total finite.
const maxCellValue = 1e15

var numberRe = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]{1,3})?$`)

// cellQuality counts cells that could not be reported as numbers.
type cellQuality struct{ missing, unreadable int }

// number parses a non-negative decimal cell. Missing and unreadable cells are nil and
// counted, never replaced by zero. A number too large to be real means a corrupt file.
func (q *cellQuality) number(cell []byte) (*float64, error) {
	if isMissing(cell) {
		q.missing++
		return nil, nil
	}
	if numberRe.Match(cell) {
		// An overflow is reported as +Inf, which the limit also rejects.
		v, _ := strconv.ParseFloat(string(cell), 64)
		if v > maxCellValue {
			return nil, formatErrorf("a numeric cell is implausibly large")
		}
		return &v, nil
	}
	q.unreadable++
	return nil, nil
}

func (q cellQuality) warnings() []Warning {
	var out []Warning
	if q.missing > 0 {
		out = append(out, Warning{"missing_values", fmt.Sprintf("%d numeric cells in the matching rows are \"NA\" or blank upstream; they are reported as null, not 0.", q.missing)})
	}
	if q.unreadable > 0 {
		out = append(out, Warning{"unreadable_values", fmt.Sprintf("%d numeric cells in the matching rows contain non-numeric text upstream (for example \"True\"); they are reported as null, not 0.", q.unreadable)})
	}
	return out
}

// sum accumulates a total and stays nil until a readable value is added.
type sum struct{ total *float64 }

func (s *sum) add(v *float64) {
	if v == nil {
		return
	}
	if s.total == nil {
		s.total = new(float64)
	}
	*s.total += *v
}

// rounded returns the total with the three decimals used upstream.
func (s *sum) rounded() *float64 {
	if s.total == nil {
		return nil
	}
	v := math.Round(*s.total*1000) / 1000
	return &v
}

// pager keeps only the rows of the requested page while counting every match.
type pager[T any] struct {
	limit, offset, matched int
	rows                   []T
}

// match counts one matching row and reports whether it belongs to the page.
func (p *pager[T]) match() bool {
	p.matched++
	return p.matched > p.offset && len(p.rows) < p.limit
}

func (p *pager[T]) page() Page {
	out := Page{TotalMatched: p.matched, Offset: p.offset, Limit: p.limit, Returned: len(p.rows)}
	if next := p.offset + len(p.rows); len(p.rows) > 0 && next < p.matched {
		out.NextOffset = &next
	}
	return out
}
