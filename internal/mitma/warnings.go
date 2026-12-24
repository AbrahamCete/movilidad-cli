package mitma

import "strconv"

// methodologyBreak is the first date computed with the 2025 methodology.
const methodologyBreak = "2025-07-01"

var (
	warnSparse = Warning{"sparse_dates", "Daily files are not continuous: some days or months between the first and last date are missing. Check this listing instead of assuming that a date exists."}

	warnSparseSince = Warning{"sparse_dates_since_2025_07", "MITMA stopped publishing continuous daily files after June 2025: as of December 2026 only a few selected days exist (in August, October, and December 2025). List the dates before planning a series."}

	warnMethodology = Warning{"methodology_break_2025_07", "MITMA changed the methodology on 2025-07-01 (filtering of static IoT devices). Volumes before and after that date are not directly comparable."}

	warnPartialMonth = Warning{"partial_months_since_2025_07", "As of December 2026, MITMA has published only a few days of data for each month since July 2025, and the totals of those months cover only those days. Do not read the drop as a fall in mobility."}

	warnZoneIDs = Warning{"mitma_zone_ids", "Zones are MITMA zones, not INE municipalities: IDs ending in _AM or _AD group several small municipalities or districts, and 11-digit IDs are shared rural territories. Map them to INE codes with the zones command (MCP: movilidad_search_zones)."}

	warnMixedLevels = Warning{"mixed_zone_levels", "Residence and stay use different levels: large municipalities appear as 7-digit districts in zona_residencia (2807911) but as whole municipalities in zona_pernoctacion (28079). Do not join both columns directly."}

	warnCorruptedNames = Warning{"corrupted_upstream_names", "Some returned names are corrupted in the MITMA file: a final \"Í\" stands for \"à\" (\"CalviÍ\" is Calvià). They are reported as published; a search finds them by either spelling."}

	warnNoRows = Warning{"no_matching_rows", "The file exists but no row matches the filters. Check the MITMA zone ID with the zones command (MCP: movilidad_search_zones); an INE code can belong to a grouped _AM zone."}
)

func itoa(n int) string { return strconv.Itoa(n) }

// zoneLevel classifies a MITMA zone ID by its documented shape.
func zoneLevel(id *string) string {
	if id == nil {
		return "unknown"
	}
	s := *id
	switch {
	case !residenceZoneRe.MatchString(s):
		return "unknown"
	case len(s) == 5:
		return "municipality"
	case len(s) == 7:
		return "district"
	case len(s) == 8:
		return "municipality_group"
	case len(s) == 10:
		return "district_group"
	}
	return "shared_territory"
}
