package mitma

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
)

const (
	monthlyHeader   = "año|mes|tipo_movilidad|distancia|viajes|viajes_km"
	zoneMapHeader   = "seccion_ine|distrito_ine|municipio_ine|distrito_mitma|municipio_mitma|gau_mitma"
	zoneNamesHeader = "|ID|name"
	overnightHeader = "fecha|zona_residencia|zona_pernoctacion|personas"
	peopleHeader    = "fecha|zona_pernoctacion|edad|sexo|numero_viajes|personas"

	monthlyLabel   = "the monthly aggregates file"
	zoneMapLabel   = "the zoning relation file"
	zoneNamesLabel = "the zone names file"
)

// fetchCSV returns a small cached CSV after checking its complete structure.
func (c *Client) fetchCSV(ctx context.Context, path, header, label string) (payload, bool, error) {
	return c.fetchSmall(ctx, path, nil, label, func(b []byte) error {
		return scanPipeCSV(ctx, bytes.NewReader(b), header, func([][]byte) error { return nil })
	})
}

// Monthly returns monthly national aggregates.
func (c *Client) Monthly(ctx context.Context, q MonthlyQuery) (*MonthlyResult, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx)
	defer cancel()
	p, cached, err := c.fetchCSV(ctx, monthlyPath, monthlyHeader, monthlyLabel)
	if err != nil {
		return nil, err
	}
	var (
		months  []string
		quality cellQuality
		latest  string
		pg      = pager[MonthlyRow]{limit: q.Limit, offset: q.Offset, rows: []MonthlyRow{}}
	)
	err = scanPipeCSV(ctx, bytes.NewReader(p.body), monthlyHeader, func(f [][]byte) error {
		month := string(f[0]) + "-" + string(f[1])
		if !validMonth(month) {
			return formatErrorf("invalid month")
		}
		if len(months) == 0 || months[len(months)-1] != month {
			months = append(months, month)
		}
		if (q.From != "" && month < q.From) || (q.To != "" && month > q.To) ||
			(q.Type != "" && string(f[2]) != MobilityTypes[q.Type]) ||
			(q.Distance != "" && string(f[3]) != q.Distance) {
			return nil
		}
		latest = max(latest, month)
		trips, err := quality.number(f[4])
		if err != nil {
			return err
		}
		tripKm, err := quality.number(f[5])
		if err != nil {
			return err
		}
		if pg.match() {
			pg.rows = append(pg.rows, MonthlyRow{month, string(f[2]), optionalText(f[3]), trips, tripKm})
		}
		return nil
	})
	if err != nil {
		return nil, readError(ctx, err, monthlyLabel)
	}
	slices.Sort(months)
	months = slices.Compact(months)
	res := &MonthlyResult{
		Page: pg.page(), Rows: pg.rows,
		FirstMonth: months[0], LastMonth: months[len(months)-1],
		Warnings: []Warning{},
		Source:   c.source("monthly aggregated mobility", cached, p, monthlyPath),
	}
	// Gaps are reported for the requested range, clipped to the published one.
	first, last := max(res.FirstMonth, q.From), res.LastMonth
	if q.To != "" {
		last = min(last, q.To)
	}
	res.MissingMonths = missingMonths(months, first, last)
	if len(res.MissingMonths) > 0 {
		msg := "The file has no data for: " + strings.Join(res.MissingMonths, ", ") + "."
		if slices.Contains(res.MissingMonths, "2023-10") || slices.Contains(res.MissingMonths, "2023-11") {
			msg += " MITMA withdrew October and November 2023 because of an incident at the mobile operator."
		}
		res.Warnings = append(res.Warnings, Warning{"missing_months", msg})
	}
	if latest >= methodologyBreak[:7] {
		res.Warnings = append(res.Warnings, warnMethodology, warnPartialMonth)
	}
	res.Warnings = append(res.Warnings, quality.warnings()...)
	if pg.matched == 0 {
		res.Warnings = append(res.Warnings, Warning{"no_matching_rows", "The file has no rows for these filters. Published months run from " + res.FirstMonth + " to " + res.LastMonth + ", with the gaps listed in missing_months."})
	}
	return res, nil
}

// Zones searches MITMA municipal zones and their INE equivalents.
func (c *Client) Zones(ctx context.Context, q ZonesQuery) (*ZonesResult, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx)
	defer cancel()
	relation, cachedMap, err := c.fetchCSV(ctx, zoneMapPath, zoneMapHeader, zoneMapLabel)
	if err != nil {
		return nil, err
	}
	nameFile, cachedNames, err := c.fetchCSV(ctx, zoneNamesPath, zoneNamesHeader, zoneNamesLabel)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	err = scanPipeCSV(ctx, bytes.NewReader(nameFile.body), zoneNamesHeader, func(f [][]byte) error {
		if !isMissing(f[1]) && !isMissing(f[2]) {
			names[string(f[1])] = string(f[2])
		}
		return nil
	})
	if err != nil {
		return nil, readError(ctx, err, zoneNamesLabel)
	}
	zones, err := groupZones(ctx, relation.body, names)
	if err != nil {
		return nil, readError(ctx, err, zoneMapLabel)
	}

	match := zoneMatcher(q.Query)
	pg := pager[Zone]{limit: q.Limit, offset: q.Offset, rows: []Zone{}}
	unmapped := 0
	for _, z := range zones {
		if !match(z) {
			continue
		}
		if len(z.MunicipiosINE) == 0 {
			unmapped++
		}
		if pg.match() {
			pg.rows = append(pg.rows, *z)
		}
	}
	res := &ZonesResult{
		Page: pg.page(), Rows: pg.rows,
		Warnings: []Warning{warnZoneIDs},
		Source:   c.source("MITMA zoning and INE relation", cachedMap && cachedNames, relation, zoneMapPath, zoneNamesPath),
	}
	if slices.ContainsFunc(pg.rows, func(z Zone) bool { return z.Nombre != nil && isCorruptedName(*z.Nombre) }) {
		res.Warnings = append(res.Warnings, warnCorruptedNames)
	}
	if unmapped > 0 {
		res.Warnings = append(res.Warnings, Warning{"zones_without_ine_code", itoa(unmapped) + " matching zones have \"NA\" instead of INE codes upstream; their municipios_ine list is empty."})
	}
	if pg.matched == 0 {
		res.Warnings = append(res.Warnings, Warning{"no_matching_rows", "No zone matches this name or code. Check the spelling or try a shorter part of the name. Grouped zones carry the name of only one of their municipalities, so search for the others by 5-digit INE code."})
	}
	return res, nil
}

// groupZones folds the census-section rows into one entry per municipal zone.
func groupZones(ctx context.Context, relation []byte, names map[string]string) ([]*Zone, error) {
	var zones []*Zone
	byID := map[string]*Zone{}
	addTo := func(list *[]string, cell []byte) {
		if s := string(cell); !isMissing(cell) && !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	err := scanPipeCSV(ctx, bytes.NewReader(relation), zoneMapHeader, func(f [][]byte) error {
		if isMissing(f[4]) {
			return formatErrorf("missing municipio_mitma")
		}
		z := byID[string(f[4])]
		if z == nil {
			id := string(f[4])
			z = &Zone{MunicipioMitma: id, Level: zoneLevel(&id), GauMitma: optionalText(f[5]), MunicipiosINE: []string{}, DistritosMitma: []string{}}
			if name, ok := names[id]; ok {
				z.Nombre = &name
			}
			byID[id] = z
			zones = append(zones, z)
		}
		if !isMissing(f[0]) {
			z.SeccionesCensales++
		}
		addTo(&z.MunicipiosINE, f[2])
		addTo(&z.DistritosMitma, f[3])
		return nil
	})
	return zones, err
}

// zoneMatcher matches codes by prefix and any other text by name or urban area (GAU).
func zoneMatcher(query string) func(*Zone) bool {
	text := foldText(query)
	if text == "" {
		return func(*Zone) bool { return true }
	}
	if text[0] >= '0' && text[0] <= '9' {
		code := strings.ToUpper(text)
		hit := func(id string) bool {
			// 11-digit IDs start with 340 (country code), which would look like Palencia.
			return strings.HasPrefix(id, code) && (len(id) != 11 || len(code) > 7)
		}
		return func(z *Zone) bool {
			return hit(z.MunicipioMitma) || slices.ContainsFunc(z.MunicipiosINE, hit) || slices.ContainsFunc(z.DistritosMitma, hit)
		}
	}
	return func(z *Zone) bool {
		return (z.Nombre != nil && slices.ContainsFunc(searchNames(*z.Nombre), func(s string) bool { return strings.Contains(s, text) })) ||
			(z.GauMitma != nil && strings.Contains(foldText(*z.GauMitma), text))
	}
}

// streamDaily scans one daily file and checks that every row belongs to the date.
func (c *Client) streamDaily(ctx context.Context, prefix, suffix, dataset, date, header string, row func(f [][]byte) error) (Source, error) {
	compact := strings.ReplaceAll(date, "-", "")
	path := "/" + prefix + date[:7] + "/" + compact + suffix
	label := "the " + dataset + " file for " + date
	p, err := c.streamGzip(ctx, path, label, func(r io.Reader) error {
		return scanPipeCSV(ctx, r, header, func(f [][]byte) error {
			if string(f[0]) != compact {
				return formatErrorf("a row belongs to another date")
			}
			return row(f)
		})
	})
	if nf, ok := err.(*NotFoundError); ok {
		return Source{}, &NotFoundError{Message: nf.Message + ". Dates are not continuous: list them with 'movilidad dates --dataset " + dataset + "' (MCP: movilidad_list_dates)"}
	}
	if err != nil {
		return Source{}, err
	}
	return c.source("daily "+dataset+" by municipality", false, p, path), nil
}

func dailyWarnings(date string, matched int, quality cellQuality, extra ...Warning) []Warning {
	out := append([]Warning{warnZoneIDs}, extra...)
	if date >= methodologyBreak {
		out = append(out, warnSparseSince, warnMethodology)
	}
	out = append(out, quality.warnings()...)
	if matched == 0 {
		out = append(out, warnNoRows)
	}
	return out
}

// matchesResidence compares a residence zone. A 5-digit municipality also matches its
// 7-digit districts, because upstream splits large municipalities.
func matchesResidence(cell []byte, want string) bool {
	if want == "" || string(cell) == want {
		return true
	}
	return len(want) == 5 && (len(cell) == 7 || len(cell) == 10) && string(cell[:5]) == want
}

// Overnight returns overnight stays by residence and stay zone for one day.
func (c *Client) Overnight(ctx context.Context, q OvernightQuery) (*OvernightResult, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx)
	defer cancel()
	var (
		quality cellQuality
		people  sum
		pg      = pager[OvernightRow]{limit: q.Limit, offset: q.Offset, rows: []OvernightRow{}}
	)
	src, err := c.streamDaily(ctx, overnightPrefix, overnightSuffix, DatasetOvernight, q.Date, overnightHeader, func(f [][]byte) error {
		if (q.Zone != "" && string(f[2]) != q.Zone) || !matchesResidence(f[1], q.Residence) {
			return nil
		}
		n, err := quality.number(f[3])
		if err != nil {
			return err
		}
		people.add(n)
		if pg.match() {
			home, stay := optionalText(f[1]), optionalText(f[2])
			pg.rows = append(pg.rows, OvernightRow{home, zoneLevel(home), stay, zoneLevel(stay), n})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &OvernightResult{
		Date: q.Date, Page: pg.page(), PersonasSum: people.rounded(), Rows: pg.rows,
		Warnings: dailyWarnings(q.Date, pg.matched, quality, warnMixedLevels),
		Source:   src,
	}, nil
}

// People returns people by age, sex, and number of trips for one day.
func (c *Client) People(ctx context.Context, q PeopleQuery) (*PeopleResult, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := withDefaultTimeout(ctx)
	defer cancel()
	var (
		quality cellQuality
		people  sum
		pg      = pager[PeopleRow]{limit: q.Limit, offset: q.Offset, rows: []PeopleRow{}}
	)
	src, err := c.streamDaily(ctx, peoplePrefix, peopleSuffix, DatasetPeople, q.Date, peopleHeader, func(f [][]byte) error {
		for i, want := range [...]string{q.Zone, q.Age, q.Sex, q.Trips} {
			if want != "" && string(f[i+1]) != want {
				return nil
			}
		}
		n, err := quality.number(f[5])
		if err != nil {
			return err
		}
		people.add(n)
		if pg.match() {
			pg.rows = append(pg.rows, PeopleRow{optionalText(f[1]), optionalText(f[2]), optionalText(f[3]), optionalText(f[4]), n})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &PeopleResult{
		Date: q.Date, Page: pg.page(), PersonasSum: people.rounded(), Rows: pg.rows,
		Warnings: dailyWarnings(q.Date, pg.matched, quality),
		Source:   src,
	}, nil
}
