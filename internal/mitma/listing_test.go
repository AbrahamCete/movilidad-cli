package mitma

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AbrahamCete/movilidad-cli/internal/mitmatest"
)

func overnightKey(day string) string {
	return overnightPrefix + day[:4] + "-" + day[4:6] + "/" + day + overnightSuffix
}

func TestDatesReportRealCoverage(t *testing.T) {
	c, srv := newTestClient(t)
	srv.Keys = []string{overnightPrefix}
	for d := 1; d <= 30; d++ {
		srv.Keys = append(srv.Keys, overnightKey(fmt.Sprintf("202506%02d", d)))
	}
	srv.Keys = append(srv.Keys, overnightKey("20250808"), overnightKey("20251206"), overnightKey("20251208"),
		overnightPrefix+"2025-12/README.txt", overnightPrefix+"2025-12/20251108"+overnightSuffix)
	res, err := c.Dates(context.Background(), DatesQuery{Dataset: DatasetOvernight})
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 33 || res.FirstDate != "2025-06-01" || res.LastDate != "2025-12-08" {
		t.Fatalf("result = %+v", res)
	}
	if !res.Months[0].Complete || res.Months[1].Complete || res.Months[2].Files != 2 || res.Months[2].Dates != nil {
		t.Errorf("months = %+v", res.Months)
	}
	if !slices.Equal(res.MissingMonths, []string{"2025-07", "2025-09", "2025-10", "2025-11"}) {
		t.Errorf("missing = %v", res.MissingMonths)
	}
	w := codes(res.Warnings)
	for _, want := range []string{"sparse_dates", "sparse_dates_since_2025_07", "methodology_break_2025_07", "unrecognized_files"} {
		if !w[want] {
			t.Errorf("missing warning %s", want)
		}
	}

	month, err := c.Dates(context.Background(), DatesQuery{Dataset: DatasetOvernight, Month: "2025-12"})
	if err != nil || !slices.Equal(month.Months[0].Dates, []string{"2025-12-06", "2025-12-08"}) {
		t.Fatalf("month = %+v, %v", month, err)
	}
	var nf *NotFoundError
	if _, err := c.Dates(context.Background(), DatesQuery{Dataset: DatasetOvernight, Month: "2025-09"}); !errors.As(err, &nf) {
		t.Fatalf("empty month: %v", err)
	}
}

func TestListingFollowsContinuationTokens(t *testing.T) {
	const token = "a+b/c=="
	prefix := overnightPrefix + "2025-12/"
	tests := []struct {
		name  string
		pages map[string]string // continuation token to body
		want  string            // error text, or empty
	}{
		{"two pages", map[string]string{
			"":    mitmatest.ListingPage(prefix, []string{overnightKey("20251206")}, nil, token),
			token: mitmatest.ListingPage(prefix, []string{overnightKey("20251207")}, nil, ""),
		}, ""},
		{"repeated token", map[string]string{
			"":    mitmatest.ListingPage(prefix, []string{overnightKey("20251206")}, nil, token),
			token: mitmatest.ListingPage(prefix, []string{overnightKey("20251207")}, nil, token),
		}, "repeated a continuation token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, srv := newTestClient(t)
			srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
				_, _ = io.WriteString(w, tt.pages[r.URL.Query().Get("continuation-token")])
				return true
			}
			res, err := c.Dates(context.Background(), DatesQuery{Dataset: DatasetOvernight, Month: "2025-12"})
			if tt.want == "" {
				if err != nil || res.Files != 2 {
					t.Fatalf("result = %+v, %v", res, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}

	t.Run("endless pages", func(t *testing.T) {
		c, srv := newTestClient(t)
		srv.Before = func(w http.ResponseWriter, r *http.Request) bool {
			_, _ = io.WriteString(w, mitmatest.ListingPage(prefix, nil, nil, fmt.Sprint("t", srv.Hits.Load())))
			return true
		}
		_, err := c.Dates(context.Background(), DatesQuery{Dataset: DatasetOvernight, Month: "2025-12"})
		if err == nil || srv.Hits.Load() != maxListingPages {
			t.Fatalf("err = %v after %d requests", err, srv.Hits.Load())
		}
	})
}

func TestParseListingRejectsUnsafeXML(t *testing.T) {
	good := mitmatest.ListingPage("p/", []string{"p/a"}, []string{"p/b/"}, "")
	if page, err := parseListing([]byte(good), "p/"); err != nil || len(page.keys) != 1 || len(page.folders) != 1 {
		t.Fatalf("valid listing: %+v, %v", page, err)
	}
	many := make([]string, maxListingKeys+1)
	for i := range many {
		many[i] = "p/x"
	}
	for name, raw := range map[string]string{
		"doctype":          strings.Replace(good, "\n", "\n<!DOCTYPE x [<!ENTITY e \"v\">]>", 1),
		"custom entity":    strings.Replace(good, "p/a", "&e;", 1),
		"html page":        "<!DOCTYPE html><html></html>",
		"other root":       "<Error><Code>AccessDenied</Code></Error>",
		"other namespace":  strings.Replace(good, "s3.amazonaws.com", "example.com", 1),
		"truncated body":   good[:len(good)-20],
		"unclosed tag":     strings.Replace(good, "</Key>", "", 1),
		"other prefix":     strings.Replace(good, "<Prefix>p/<", "<Prefix>q/<", 1),
		"wrong key count":  strings.Replace(good, "<KeyCount>2<", "<KeyCount>3<", 1),
		"no IsTruncated":   strings.Replace(good, "<IsTruncated>false</IsTruncated>", "", 1),
		"no token":         strings.Replace(good, ">false<", ">true<", 1),
		"repeated element": strings.Replace(good, "<KeyCount>2</KeyCount>", "<KeyCount>2</KeyCount><KeyCount>2</KeyCount>", 1),
		"second root":      good + "<ListBucketResult/>",
		"trailing text":    good + "x",
		"deep nesting":     strings.Replace(good, "</ListBucketResult>", strings.Repeat("<a>", 9)+strings.Repeat("</a>", 9)+"</ListBucketResult>", 1),
		"too many keys":    mitmatest.ListingPage("p/", many, nil, ""),
		"empty":            "",
	} {
		if raw == good {
			t.Fatalf("%s: case does not change the document", name)
		}
		if _, err := parseListing([]byte(raw), "p/"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
