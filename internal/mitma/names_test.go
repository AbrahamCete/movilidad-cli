package mitma

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/AbrahamCete/movilidad-cli/internal/mitmatest"
)

// newNamesClient serves zones whose names are copied from the live names file.
func newNamesClient(t *testing.T) *Client {
	t.Helper()
	c, srv := newTestClient(t)
	relation, names := zoneMapHeader+"\n", zoneNamesHeader+"\n"
	for _, z := range [][2]string{
		{"03050", "Campello, el"},
		{"03077", "Fondó de les Neus, el/Hondón de las Nieves"},
		{"07011", "CalviÍ"},
		{"08089", "GavÍ"},
		{"08101", "Hospitalet de Llobregat, L'"},
		{"08169", "Prat de Llobregat, El"},
		{"08903", "Ametlla del Vallès, L’"}, // curly apostrophe
		{"15030", "Coruña, A"},
		{"28054", "Escorial, El"},
		{"28131", "San Lorenzo de El Escorial"},
		{"30041", "Unión, La"},
		{"47075", "Íscar"},
		{"99001_AM", "Vila, Sa agregacion de municipios"},
	} {
		relation += "NA|NA|NA|" + z[0] + "|" + z[0] + "|" + z[0] + "\n"
		names += "0|" + z[0] + "|" + z[1] + "\n"
	}
	srv.Bodies[mitmatest.ZoneMapPath] = []byte(relation)
	srv.Bodies[mitmatest.ZoneNamesPath] = []byte(names)
	return c
}

func TestZonesSearchByNaturalName(t *testing.T) {
	c := newNamesClient(t)
	tests := []struct {
		query string
		want  []string // official names, verbatim
	}{
		{"El Prat de Llobregat", []string{"Prat de Llobregat, El"}},
		{"Prat de Llobregat, El", []string{"Prat de Llobregat, El"}},
		{"L'Hospitalet de Llobregat", []string{"Hospitalet de Llobregat, L'"}},
		{"L’Hospitalet de Llobregat", []string{"Hospitalet de Llobregat, L'"}},
		{"l'ametlla", []string{"Ametlla del Vallès, L’"}},
		{"A Coruña", []string{"Coruña, A"}},
		{"La Unión", []string{"Unión, La"}},
		{"El Escorial", []string{"Escorial, El", "San Lorenzo de El Escorial"}},
		{"el Campello", []string{"Campello, el"}},
		{"el Fondó de les Neus", []string{"Fondó de les Neus, el/Hondón de las Nieves"}},
		{"Hondón de las Nieves", []string{"Fondó de les Neus, el/Hondón de las Nieves"}},
		{"sa vila", []string{"Vila, Sa agregacion de municipios"}},
		{"Calvià", []string{"CalviÍ"}},
		{"calvia", []string{"CalviÍ"}},
		{"CalviÍ", []string{"CalviÍ"}},
		{"Gavà", []string{"GavÍ"}},
		{"àscar", nil}, // a leading Í is correct
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			res, err := c.Zones(context.Background(), ZonesQuery{Query: tt.query, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, z := range res.Rows {
				got = append(got, text(z.Nombre))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("names = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestZonesWarnAboutCorruptedNames(t *testing.T) {
	c := newNamesClient(t)
	tests := []struct {
		name string
		q    ZonesQuery
		want bool
	}{
		{"corrupted name", ZonesQuery{Query: "calvia", Limit: 10}, true},
		{"corrupted name found by code", ZonesQuery{Query: "08089", Limit: 10}, true},
		{"correct names", ZonesQuery{Query: "Llobregat", Limit: 10}, false},
		{"leading capital", ZonesQuery{Query: "iscar", Limit: 10}, false},
		{"corrupted name outside the page", ZonesQuery{Limit: 1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := c.Zones(context.Background(), tt.q)
			if err != nil || res.Returned == 0 {
				t.Fatalf("result = %+v, %v", res, err)
			}
			if got := codes(res.Warnings)["corrupted_upstream_names"]; got != tt.want {
				t.Errorf("warnings = %+v, want corrupted_upstream_names = %t", res.Warnings, tt.want)
			}
		})
	}
}

func TestZonesNoMatchHint(t *testing.T) {
	c := newNamesClient(t)
	res, err := c.Zones(context.Background(), ZonesQuery{Query: "nowhere", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range res.Warnings {
		if w.Code == "no_matching_rows" {
			if !strings.Contains(w.Message, "spelling") || !strings.Contains(w.Message, "5-digit INE code") {
				t.Errorf("hint = %q", w.Message)
			}
			return
		}
	}
	t.Errorf("warnings = %+v", res.Warnings)
}

func TestImplausibleNumbersAreUpstreamErrors(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		cell string
		ok   bool
	}{{"1e15", true}, {"1.1e15", false}, {"1e306", false}, {"1e308", false}, {"1e999", false}} {
		t.Run(tt.cell, func(t *testing.T) {
			c, srv := newTestClient(t)
			srv.Bodies[mitmatest.MonthlyPath] = []byte(monthlyHeader + "\n2024|01|x|2-10|1|" + tt.cell + "\n")
			srv.Bodies[mitmatest.OvernightPath] = mitmatest.Gzip(overnightHeader + "\n" + strings.Repeat("20251208|28079|28079|"+tt.cell+"\n", 3))
			srv.Bodies[mitmatest.PeoplePath] = mitmatest.Gzip(peopleHeader + "\n20241231|28079|0-25|hombre|0|" + tt.cell + "\n")
			_, monthly := c.Monthly(ctx, MonthlyQuery{Limit: 1})
			_, overnight := c.Overnight(ctx, OvernightQuery{Date: "2025-12-08", Limit: 1})
			_, people := c.People(ctx, PeopleQuery{Date: "2024-12-31", Limit: 1})
			for name, err := range map[string]error{"monthly": monthly, "overnight": overnight, "people": people} {
				var up *UpstreamError
				if tt.ok != (err == nil) || (!tt.ok && (!errors.As(err, &up) || !strings.Contains(up.Message, "implausibly large"))) {
					t.Errorf("%s: err = %v, want success = %t", name, err, tt.ok)
				}
			}
		})
	}
}
