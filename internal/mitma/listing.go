package mitma

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	s3Namespace      = "http://s3.amazonaws.com/doc/2006-03-01/"
	maxListingPages  = 20
	maxListingDepth  = 8
	maxListingKeys   = 1000 // S3 page size limit
	maxTokenBytes    = 2048
	listingPageLabel = "the MITMA file listing"
)

type listingPage struct {
	keys      []string
	folders   []string // CommonPrefixes, only with a delimiter
	truncated bool
	next      string
}

// parseListing reads one S3 ListObjectsV2 page token by token. It rejects DTDs, custom
// entities, unexpected roots, repeated scalars, and pages whose key count disagrees.
func parseListing(raw []byte, prefix string) (listingPage, error) {
	var (
		out     listingPage
		path    []string
		text    strings.Builder
		scalars = map[string]string{}
		gotRoot bool
	)
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	dec.Entity = map[string]string{}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, formatErrorf("malformed XML")
		}
		switch t := tok.(type) {
		case xml.Directive:
			return out, formatErrorf("XML directives are not allowed")
		case xml.StartElement:
			if len(path) == 0 {
				if gotRoot || t.Name.Local != "ListBucketResult" || t.Name.Space != s3Namespace {
					return out, formatErrorf("unexpected XML root element")
				}
				gotRoot = true
			}
			if len(path) >= maxListingDepth {
				return out, formatErrorf("XML nesting is too deep")
			}
			path = append(path, t.Name.Local)
			text.Reset()
		case xml.CharData:
			if len(path) == 0 && len(bytes.TrimSpace(t)) > 0 {
				return out, formatErrorf("unexpected text outside the XML root")
			}
			text.Write(t)
		case xml.EndElement:
			switch where := strings.Join(path[1:], "/"); where {
			case "Contents/Key":
				out.keys = append(out.keys, text.String())
			case "CommonPrefixes/Prefix":
				out.folders = append(out.folders, text.String())
			case "Prefix", "IsTruncated", "NextContinuationToken", "KeyCount":
				if _, dup := scalars[where]; dup {
					return out, formatErrorf("repeated %s element", where)
				}
				scalars[where] = text.String()
			}
			if len(out.keys)+len(out.folders) > maxListingKeys {
				return out, formatErrorf("too many keys in one page")
			}
			path = path[:len(path)-1]
			text.Reset()
		}
	}
	if !gotRoot {
		return out, formatErrorf("missing XML root element")
	}
	if scalars["Prefix"] != prefix {
		return out, formatErrorf("listing is for a different prefix")
	}
	if n, ok := scalars["KeyCount"]; ok && n != itoa(len(out.keys)+len(out.folders)) {
		return out, formatErrorf("key count does not match the listed keys")
	}
	switch scalars["IsTruncated"] {
	case "false":
	case "true":
		out.truncated = true
		out.next = scalars["NextContinuationToken"]
		if out.next == "" || len(out.next) > maxTokenBytes {
			return out, formatErrorf("truncated listing without a usable continuation token")
		}
	default:
		return out, formatErrorf("missing or invalid IsTruncated element")
	}
	return out, nil
}

// list reads a complete listing, following continuation tokens. It fails rather than
// return a partial listing. A non-empty delimiter groups deeper keys into folders.
func (c *Client) list(ctx context.Context, prefix, delimiter string) (listingPage, payload, bool, error) {
	var all listingPage
	var first payload
	allCached := true
	seen := map[string]bool{}
	query := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	if delimiter != "" {
		query.Set("delimiter", delimiter)
	}
	for page := 0; page < maxListingPages; page++ {
		var parsed listingPage
		p, cached, err := c.fetchSmall(ctx, "/", query, listingPageLabel, func(b []byte) error {
			_, err := parseListing(b, prefix)
			return err
		})
		if err == nil {
			parsed, err = parseListing(p.body, prefix)
		}
		if err != nil {
			return listingPage{}, payload{}, false, readError(ctx, err, listingPageLabel)
		}
		if page == 0 {
			first = p
		}
		allCached = allCached && cached
		all.keys = append(all.keys, parsed.keys...)
		all.folders = append(all.folders, parsed.folders...)
		if !parsed.truncated {
			return all, first, allCached, nil
		}
		if seen[parsed.next] {
			return listingPage{}, payload{}, false, &UpstreamError{Message: "MITMA repeated a continuation token in the file listing"}
		}
		seen[parsed.next] = true
		query.Set("continuation-token", parsed.next)
	}
	return listingPage{}, payload{}, false, &UpstreamError{Message: "MITMA file listing exceeded the page safety limit"}
}

// listAllKeys lists every daily file of a dataset, one year per request. A year always
// fits in one page, which matters because the firewall in front of the bucket answers
// HTTP 403 to some of the opaque continuation tokens that S3 issues.
func (c *Client) listAllKeys(ctx context.Context, base string) ([]string, payload, bool, error) {
	root, first, allCached, err := c.list(ctx, base, "/")
	if err != nil {
		return nil, payload{}, false, err
	}
	var years []string
	for _, folder := range root.folders {
		month := strings.TrimSuffix(strings.TrimPrefix(folder, base), "/")
		if validMonth(month) {
			years = append(years, month[:4])
		}
	}
	slices.Sort(years)
	keys := root.keys
	for _, year := range slices.Compact(years) {
		page, _, cached, err := c.list(ctx, base+year+"-", "")
		if err != nil {
			return nil, payload{}, false, err
		}
		allCached = allCached && cached
		keys = append(keys, page.keys...)
	}
	return keys, first, allCached, nil
}

// dateFromKey extracts the ISO date from <prefix>YYYY-MM/YYYYMMDD<suffix>.
func dateFromKey(key, prefix, suffix string) (string, bool) {
	rest, ok := strings.CutPrefix(key, prefix)
	if !ok {
		return "", false
	}
	month, file, ok := strings.Cut(rest, "/")
	if !ok {
		return "", false
	}
	day, ok := strings.CutSuffix(file, suffix)
	if !ok || len(day) != 8 {
		return "", false
	}
	t, err := time.Parse("20060102", day)
	if err != nil || t.Format("2006-01") != month {
		return "", false
	}
	return t.Format(time.DateOnly), true
}

// Dates lists the daily files that MITMA really publishes for a dataset.
func (c *Client) Dates(ctx context.Context, q DatesQuery) (*DatesResult, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx)
	defer cancel()
	base, suffix := overnightPrefix, overnightSuffix
	if q.Dataset == DatasetPeople {
		base, suffix = peoplePrefix, peopleSuffix
	}
	var (
		keys   []string
		p      payload
		cached bool
		err    error
	)
	listed := url.Values{"list-type": {"2"}}
	if q.Month != "" {
		listed.Set("prefix", base+q.Month+"/")
		var page listingPage
		page, p, cached, err = c.list(ctx, listed.Get("prefix"), "")
		keys = page.keys
	} else {
		listed.Set("prefix", base)
		listed.Set("delimiter", "/")
		keys, p, cached, err = c.listAllKeys(ctx, base)
	}
	if err != nil {
		return nil, err
	}
	var dates []string
	unrecognized := 0
	for _, key := range keys {
		if strings.HasSuffix(key, "/") {
			continue // folder marker
		}
		if d, ok := dateFromKey(key, base, suffix); ok {
			dates = append(dates, d)
		} else {
			unrecognized++
		}
	}
	slices.Sort(dates)
	dates = slices.Compact(dates)
	if len(dates) == 0 {
		if q.Month != "" && unrecognized == 0 {
			return nil, &NotFoundError{Message: "MITMA publishes no " + q.Dataset + " files for " + q.Month}
		}
		return nil, &UpstreamError{Message: "MITMA file listing contains no recognizable daily files"}
	}
	res := &DatesResult{
		Dataset: q.Dataset, Month: q.Month, Files: len(dates),
		FirstDate: dates[0], LastDate: dates[len(dates)-1],
		MissingMonths: []string{},
	}
	for _, d := range dates {
		if n := len(res.Months); n == 0 || res.Months[n-1].Month != d[:7] {
			res.Months = append(res.Months, MonthCoverage{Month: d[:7], CalendarDays: daysInMonth(d[:7])})
		}
		m := &res.Months[len(res.Months)-1]
		m.Files++
		m.Complete = m.Files == m.CalendarDays
		if q.Month != "" {
			m.Dates = append(m.Dates, d)
		}
	}
	present := make([]string, len(res.Months))
	for i, m := range res.Months {
		present[i] = m.Month
	}
	res.MissingMonths = missingMonths(present, present[0], present[len(present)-1])
	res.Warnings = datesWarnings(res, unrecognized)
	res.Source = c.source("daily "+q.Dataset+" file listing", cached, p, "/?"+listed.Encode())
	return res, nil
}

func datesWarnings(res *DatesResult, unrecognized int) []Warning {
	out := []Warning{}
	incomplete := len(res.MissingMonths) > 0
	for _, m := range res.Months {
		incomplete = incomplete || !m.Complete
	}
	if incomplete {
		out = append(out, warnSparse)
	}
	if res.LastDate >= methodologyBreak {
		out = append(out, warnSparseSince, warnMethodology)
	}
	if unrecognized > 0 {
		out = append(out, Warning{"unrecognized_files", itoa(unrecognized) + " listed files do not follow the daily naming pattern and were not counted."})
	}
	return out
}

func daysInMonth(month string) int {
	t, _ := time.Parse("2006-01", month)
	return t.AddDate(0, 1, -1).Day()
}

// missingMonths returns the months from first to last that are not in present.
func missingMonths(present []string, first, last string) []string {
	out := []string{}
	t, err := time.Parse("2006-01", first)
	if err != nil {
		return out
	}
	for m := first; m <= last; m = t.Format("2006-01") {
		if !slices.Contains(present, m) {
			out = append(out, m)
		}
		t = t.AddDate(0, 1, 0)
	}
	return out
}
