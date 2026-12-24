package mitma

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/AbrahamCete/movilidad-cli/internal/mitmatest"
)

func TestMonthlyKeepsMissingCellsNull(t *testing.T) {
	c, _ := newTestClient(t)
	res, err := c.Monthly(context.Background(), MonthlyQuery{From: "2025-08", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 3 {
		t.Fatalf("rows = %+v", res.Rows)
	}
	na, blank := res.Rows[1], res.Rows[2]
	if na.DistanciaKm != nil || na.Viajes == nil || *na.Viajes != 107507.062 || na.ViajesKm != nil {
		t.Errorf("row with NA distance and True km = %+v", na)
	}
	if blank.Viajes != nil || blank.ViajesKm != nil {
		t.Errorf("NA and blank cells must be nil: %+v", blank)
	}
	got := codes(res.Warnings)
	for _, want := range []string{"methodology_break_2025_07", "partial_months_since_2025_07", "missing_values", "unreadable_values"} {
		if !got[want] {
			t.Errorf("missing warning %s in %v", want, got)
		}
	}
	src := res.Source
	if src.Attribution != "Datos abiertos MITMA" || !strings.HasSuffix(src.License, "MITMA%2020201203.pdf") || src.Transport != TransportLocalLoopbackOverride || text(src.LastModified) != "2026-02-23T09:10:15Z" {
		t.Errorf("source = %+v", src)
	}
}

func TestMonthlyGapsAndFilters(t *testing.T) {
	c, _ := newTestClient(t)
	tests := []struct {
		name    string
		q       MonthlyQuery
		matched int
		missing []string
		warn    string
		without string
	}{
		{"2023 gap", MonthlyQuery{From: "2023-09", To: "2023-12"}, 2, []string{"2023-10", "2023-11"}, "missing_months", "methodology_break_2025_07"},
		{"inside the gap", MonthlyQuery{From: "2023-10", To: "2023-10"}, 0, []string{"2023-10"}, "no_matching_rows", "methodology_break_2025_07"},
		{"complete range", MonthlyQuery{From: "2023-12", To: "2023-12"}, 1, []string{}, "", "missing_months"},
		{"type and distance", MonthlyQuery{From: "2025-06", Type: "international-inbound", Distance: ">50"}, 2, []string{"2025-07"}, "methodology_break_2025_07", "unreadable_values"},
		{"after the last month", MonthlyQuery{From: "2030-01"}, 0, []string{}, "no_matching_rows", "missing_months"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.q.Limit = 10
			res, err := c.Monthly(context.Background(), tt.q)
			if err != nil {
				t.Fatal(err)
			}
			got := codes(res.Warnings)
			if res.TotalMatched != tt.matched || !reflect.DeepEqual(res.MissingMonths, tt.missing) {
				t.Errorf("matched=%d missing=%v", res.TotalMatched, res.MissingMonths)
			}
			if (tt.warn != "" && !got[tt.warn]) || got[tt.without] {
				t.Errorf("warnings = %v", got)
			}
		})
	}
}

func TestPagination(t *testing.T) {
	c, _ := newTestClient(t)
	first, err := c.Monthly(context.Background(), MonthlyQuery{Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if first.TotalMatched != 6 || first.Returned != 4 || first.NextOffset == nil || *first.NextOffset != 4 {
		t.Fatalf("first page = %+v", first.Page)
	}
	last, err := c.Monthly(context.Background(), MonthlyQuery{Limit: 4, Offset: 4})
	if err != nil {
		t.Fatal(err)
	}
	if last.Returned != 2 || last.NextOffset != nil || reflect.DeepEqual(first.Rows[0], last.Rows[0]) {
		t.Fatalf("last page = %+v", last)
	}
	beyond, err := c.Monthly(context.Background(), MonthlyQuery{Limit: 4, Offset: 100})
	if err != nil || beyond.Returned != 0 || beyond.NextOffset != nil || beyond.TotalMatched != 6 {
		t.Fatalf("page beyond the end = %+v, %v", beyond, err)
	}
}

func TestZonesSearch(t *testing.T) {
	c, srv := newTestClient(t)
	tests := []struct {
		query string
		want  []string
	}{
		{"", []string{"01009_AM", "28079", "29067", "34001", "34070953018"}},
		{"madrid", []string{"28079"}},
		{"MALAGA", []string{"29067"}},
		{"Ma\u0301laga", []string{"29067"}},
		{"01013", []string{"01009_AM"}},
		{"01009_am", []string{"01009_AM"}},
		{"2807902", []string{"28079"}},
		{"34", []string{"34001"}}, // Palencia, not the shared territories that start with 34
		{"34070953018", []string{"34070953018"}},
		{"nowhere", nil},
	}
	for _, tt := range tests {
		res, err := c.Zones(context.Background(), ZonesQuery{Query: tt.query, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, z := range res.Rows {
			got = append(got, z.MunicipioMitma)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("query %q = %v, want %v", tt.query, got, tt.want)
		}
		if len(tt.want) == 0 && !codes(res.Warnings)["no_matching_rows"] {
			t.Errorf("query %q: warnings = %v", tt.query, res.Warnings)
		}
	}
	if n := srv.Hits.Load(); n != 2 {
		t.Errorf("zoning files were requested %d times, want 2 (cached)", n)
	}
}

func TestZonesGroupSections(t *testing.T) {
	c, _ := newTestClient(t)
	res, err := c.Zones(context.Background(), ZonesQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	madrid, group, shared := res.Rows[1], res.Rows[0], res.Rows[4]
	if text(madrid.Nombre) != "Madrid" || text(madrid.GauMitma) != "GAU Madrid" || madrid.SeccionesCensales != 3 ||
		!slices.Equal(madrid.DistritosMitma, []string{"2807901", "2807902"}) || !slices.Equal(madrid.MunicipiosINE, []string{"28079"}) {
		t.Errorf("madrid = %+v", madrid)
	}
	if group.Level != "municipality_group" || !slices.Equal(group.MunicipiosINE, []string{"01009", "01013"}) {
		t.Errorf("group = %+v", group)
	}
	if shared.Level != "shared_territory" || len(shared.MunicipiosINE) != 0 || shared.SeccionesCensales != 0 {
		t.Errorf("NA INE codes must stay empty: %+v", shared)
	}
	if res.Rows[3].Nombre != nil {
		t.Errorf("a zone without a published name must have a null name: %+v", res.Rows[3])
	}
	if w := codes(res.Warnings); !w["mitma_zone_ids"] || !w["zones_without_ine_code"] {
		t.Errorf("warnings = %v", w)
	}
}

func TestOvernight(t *testing.T) {
	c, _ := newTestClient(t)
	res, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Zone: "28079", Residence: "28079", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	// The 11-digit territory 28079953001 is not a district of 28079.
	if res.TotalMatched != 2 || text(res.Rows[0].ZonaResidencia) != "2807901" || res.Rows[0].ResidenceLevel != "district" || res.Rows[0].StayLevel != "municipality" {
		t.Fatalf("rows = %+v", res.Rows)
	}
	if res.Rows[1].Personas != nil || res.PersonasSum == nil || *res.PersonasSum != 1000.125 {
		t.Errorf("NA must be null and excluded from the sum: %+v sum=%v", res.Rows[1], res.PersonasSum)
	}
	w := codes(res.Warnings)
	for _, want := range []string{"mitma_zone_ids", "mixed_zone_levels", "sparse_dates_since_2025_07", "methodology_break_2025_07", "missing_values"} {
		if !w[want] {
			t.Errorf("missing warning %s", want)
		}
	}

	zero, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Residence: "0306602_AD", Limit: 10})
	if err != nil || zero.Rows[0].Personas == nil || *zero.Rows[0].Personas != 0 {
		t.Errorf("a real zero must stay zero: %+v, %v", zero, err)
	}
	none, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Zone: "01009", Limit: 10})
	if err != nil || none.PersonasSum != nil || none.Rows == nil || !codes(none.Warnings)["no_matching_rows"] {
		t.Errorf("no match = %+v, %v", none, err)
	}
}

func TestPeople(t *testing.T) {
	c, srv := newTestClient(t)
	res, err := c.People(context.Background(), PeopleQuery{Date: "2024-12-31", Zone: "28079", Trips: "2+", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalMatched != 2 || res.Returned != 1 || text(res.Rows[0].NumeroViajes) != "2+" || *res.PersonasSum != 30 {
		t.Fatalf("result = %+v", res)
	}
	if w := codes(res.Warnings); w["methodology_break_2025_07"] || !w["missing_values"] {
		t.Errorf("warnings = %v", w)
	}
	res, err = c.People(context.Background(), PeopleQuery{Date: "2024-12-31", Age: "0-25", Sex: "mujer", Limit: 5})
	if err != nil || res.TotalMatched != 1 || text(res.Rows[0].ZonaPernoctacion) != "01009_AM" {
		t.Fatalf("age and sex filter = %+v, %v", res, err)
	}
	if srv.Hits.Load() != 2 {
		t.Errorf("daily files must not be cached: %d hits", srv.Hits.Load())
	}
}

func TestUnpublishedDateIsNotFound(t *testing.T) {
	c, _ := newTestClient(t)
	_, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-09-01", Limit: 1})
	var nf *NotFoundError
	if !errors.As(err, &nf) || !strings.Contains(nf.Message, "movilidad dates --dataset overnight") {
		t.Fatalf("err = %v", err)
	}
	// A missing fixed file is an upstream problem, not a user mistake.
	srv := mitmatest.New(t)
	delete(srv.Bodies, mitmatest.MonthlyPath)
	_, err = NewClient(WithBaseURL(srv.URL)).Monthly(context.Background(), MonthlyQuery{Limit: 1})
	var up *UpstreamError
	if !errors.As(err, &up) || up.StatusCode != http.StatusNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestMalformedFilesFail(t *testing.T) {
	head := "fecha|zona_residencia|zona_pernoctacion|personas\n"
	tests := []struct {
		name, body, want string
	}{
		{"changed header", "date|a|b|c\n20251208|1|2|3\n", "column header"},
		{"missing field", head + "20251208|01001|3\n", "3 fields"},
		{"extra field", head + "20251208|01001|01001|3|4\n", "5 fields"},
		{"other date", head + "20251207|01001|01001|3\n", "another date"},
		{"no rows", head, "no data rows"},
		{"empty body", "", "column header"},
		{"blank line", head + "\n20251208|01001|01001|3\n", "empty"},
		{"invalid UTF-8", head + "20251208|\xff|01001|3\n", "UTF-8"},
		{"long line", head + strings.Repeat("9", maxLineBytes+1) + "\n", "too long"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, srv := newTestClient(t)
			srv.Bodies[mitmatest.OvernightPath] = mitmatest.Gzip(tt.body)
			_, err := c.Overnight(context.Background(), OvernightQuery{Date: "2025-12-08", Limit: 1})
			var up *UpstreamError
			if !errors.As(err, &up) || !strings.Contains(up.Message, tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestInvalidQueriesNeverReachTheNetwork(t *testing.T) {
	c, srv := newTestClient(t)
	ctx := context.Background()
	overnight := func(q OvernightQuery) error { _, err := c.Overnight(ctx, q); return err }
	people := func(q PeopleQuery) error { _, err := c.People(ctx, q); return err }
	monthly := func(q MonthlyQuery) error { _, err := c.Monthly(ctx, q); return err }
	zones := func(q ZonesQuery) error { _, err := c.Zones(ctx, q); return err }
	dates := func(q DatesQuery) error { _, err := c.Dates(ctx, q); return err }
	for name, err := range map[string]error{
		"no date":             overnight(OvernightQuery{Limit: 1}),
		"impossible date":     overnight(OvernightQuery{Date: "2025-02-30", Limit: 1}),
		"compact date":        overnight(OvernightQuery{Date: "20251208", Limit: 1}),
		"path in date":        overnight(OvernightQuery{Date: "2025-12-0/", Limit: 1}),
		"zero limit":          overnight(OvernightQuery{Date: "2025-12-08"}),
		"large limit":         overnight(OvernightQuery{Date: "2025-12-08", Limit: MaxLimit + 1}),
		"negative offset":     overnight(OvernightQuery{Date: "2025-12-08", Limit: 1, Offset: -1}),
		"district as stay":    overnight(OvernightQuery{Date: "2025-12-08", Zone: "2807901", Limit: 1}),
		"name as zone":        overnight(OvernightQuery{Date: "2025-12-08", Zone: "Madrid", Limit: 1}),
		"trailing newline":    overnight(OvernightQuery{Date: "2025-12-08", Zone: "28079\n", Limit: 1}),
		"bad residence":       overnight(OvernightQuery{Date: "2025-12-08", Residence: "2807901_AM", Limit: 1}),
		"bad age":             people(PeopleQuery{Date: "2024-12-31", Age: "0-24", Limit: 1}),
		"bad sex":             people(PeopleQuery{Date: "2024-12-31", Sex: "male", Limit: 1}),
		"bad trips":           people(PeopleQuery{Date: "2024-12-31", Trips: "3", Limit: 1}),
		"bad month":           monthly(MonthlyQuery{From: "2023-13", Limit: 1}),
		"inverted range":      monthly(MonthlyQuery{From: "2024-02", To: "2024-01", Limit: 1}),
		"bad type":            monthly(MonthlyQuery{Type: "x", Limit: 1}),
		"bad distance":        monthly(MonthlyQuery{Distance: "50", Limit: 1}),
		"empty-folding query": zones(ZonesQuery{Query: "\u0301", Limit: 1}),
		"space query":         zones(ZonesQuery{Query: "  ", Limit: 1}),
		"BiDi query":          zones(ZonesQuery{Query: "a\u202eb", Limit: 1}),
		"long query":          zones(ZonesQuery{Query: strings.Repeat("a", MaxQueryLength+1), Limit: 1}),
		"no dataset":          dates(DatesQuery{}),
		"trips dataset":       dates(DatesQuery{Dataset: "viajes"}),
		"bad listing month":   dates(DatesQuery{Dataset: "people", Month: "2024-1"}),
	} {
		var bad *ValidationError
		if !errors.As(err, &bad) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if srv.Hits.Load() != 0 {
		t.Fatalf("invalid queries made %d requests", srv.Hits.Load())
	}
}
