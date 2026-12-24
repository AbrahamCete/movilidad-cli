package mitma

import (
	"context"
	"os"
	"testing"
	"time"
)

func liveClient(t *testing.T) (*Client, context.Context) {
	t.Helper()
	if os.Getenv("MOVILIDAD_LIVE") != "1" {
		t.Skip("set MOVILIDAD_LIVE=1 to query the MITMA bucket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return NewClient(), ctx
}

func TestLiveDates(t *testing.T) {
	c, ctx := liveClient(t)
	for _, dataset := range Datasets {
		res, err := c.Dates(ctx, DatesQuery{Dataset: dataset})
		if err != nil {
			t.Fatalf("%s: %v", dataset, err)
		}
		t.Logf("%s: %d files, %s to %s, missing months %v", dataset, res.Files, res.FirstDate, res.LastDate, res.MissingMonths)
		if res.FirstDate != "2022-01-01" || res.Files < 1000 || !codes(res.Warnings)["sparse_dates"] {
			t.Errorf("%s: %+v", dataset, res.Warnings)
		}
		if codes(res.Warnings)["unrecognized_files"] {
			t.Errorf("%s: file names no longer follow the known pattern", dataset)
		}
	}
}

func TestLiveMonthly(t *testing.T) {
	c, ctx := liveClient(t)
	res, err := c.Monthly(ctx, MonthlyQuery{From: "2023-09", To: "2023-12", Limit: MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalMatched != 32 || len(res.MissingMonths) != 2 {
		t.Errorf("matched %d rows, missing %v", res.TotalMatched, res.MissingMonths)
	}
	all, err := c.Monthly(ctx, MonthlyQuery{Limit: MaxLimit})
	if err != nil || !all.Source.Cached || all.NextOffset != nil {
		t.Fatalf("whole file: %+v, %v", all, err)
	}
	for slug, label := range MobilityTypes {
		one, err := c.Monthly(ctx, MonthlyQuery{Type: slug, Limit: 1})
		if err != nil || one.TotalMatched == 0 {
			t.Errorf("type %s (%s) matches nothing: %v", slug, label, err)
		}
	}
}

func TestLiveZones(t *testing.T) {
	c, ctx := liveClient(t)
	all, err := c.Zones(ctx, ZonesQuery{Limit: MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d zones", all.TotalMatched)
	for _, z := range all.Rows {
		if z.Level == "unknown" || z.Nombre == nil {
			t.Errorf("zone without a known level or name: %+v", z)
		}
	}
	res, err := c.Zones(ctx, ZonesQuery{Query: "28079", Limit: 1})
	if err != nil || res.Returned != 1 || text(res.Rows[0].Nombre) != "Madrid" || len(res.Rows[0].DistritosMitma) != 21 {
		t.Fatalf("Madrid = %+v, %v", res, err)
	}
}

func TestLiveOvernight(t *testing.T) {
	c, ctx := liveClient(t)
	res, err := c.Overnight(ctx, OvernightQuery{Date: "2025-12-08", Zone: "28079", Residence: "28079", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalMatched != 21 || res.Returned != 5 || *res.PersonasSum < 2_000_000 || !codes(res.Warnings)["methodology_break_2025_07"] {
		t.Errorf("result = %+v", res)
	}
}

func TestLivePeople(t *testing.T) {
	c, ctx := liveClient(t)
	res, err := c.People(ctx, PeopleQuery{Date: "2024-12-31", Zone: "28079", Limit: MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	if want := len(AgeBands) * len(Sexes) * len(TripCounts); res.TotalMatched != want {
		t.Errorf("groups = %d, want %d", res.TotalMatched, want)
	}
	if *res.PersonasSum < 2_500_000 || *res.PersonasSum > 4_000_000 {
		t.Errorf("Madrid total = %v", *res.PersonasSum)
	}
}

func TestLiveUnpublishedDate(t *testing.T) {
	c, ctx := liveClient(t)
	_, err := c.Overnight(ctx, OvernightQuery{Date: "2023-10-27", Limit: 1})
	if _, ok := err.(*NotFoundError); !ok {
		t.Fatalf("err = %v", err)
	}
}
