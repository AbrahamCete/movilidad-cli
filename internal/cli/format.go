package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/AbrahamCete/movilidad-cli/internal/mitma"
	"github.com/AbrahamCete/movilidad-cli/internal/safe"
)

func writeJSON(ctx context.Context, w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeBytesContext(ctx, w, safe.WireEscapeJSON(buf.Bytes()))
}

// humanWriter builds terminal output. Every line is sanitized as a whole, so upstream
// text can never reach the terminal raw.
type humanWriter struct{ buf bytes.Buffer }

func (h *humanWriter) line(format string, args ...any) {
	h.buf.WriteString(safe.SanitizeText(fmt.Sprintf(format, args...)))
	h.buf.WriteByte('\n')
}

func (h *humanWriter) page(p mitma.Page) {
	h.line("Matched: %d  Returned: %d  Offset: %d", p.TotalMatched, p.Returned, p.Offset)
	if p.NextOffset != nil {
		h.line("Next page: --offset %d", *p.NextOffset)
	}
}

func (h *humanWriter) footer(warnings []mitma.Warning, src mitma.Source) {
	for _, w := range warnings {
		h.line("Warning [%s]: %s", w.Code, w.Message)
	}
	h.line("Source: %s (%s)", src.Attribution, src.License)
	if src.Transport == mitma.TransportLocalLoopbackOverride {
		h.line("Notice: MOVILIDAD_BASE_URL loopback override active; data was fetched from a local loopback server, not from MITMA.")
	}
}

func textOr(p *string) string {
	if p == nil {
		return "N/A"
	}
	return *p
}

func numberOr(p *float64) string {
	if p == nil {
		return "N/A"
	}
	return strconv.FormatFloat(*p, 'f', -1, 64)
}

func renderDates(h *humanWriter, r *mitma.DatesResult) {
	h.line("Dataset %s: %d daily files, %s to %s", r.Dataset, r.Files, r.FirstDate, r.LastDate)
	for _, m := range r.Months {
		h.line("  %s  %d of %d days", m.Month, m.Files, m.CalendarDays)
		for _, d := range m.Dates {
			h.line("    %s", d)
		}
	}
	if len(r.MissingMonths) > 0 {
		h.line("Months without files: %s", strings.Join(r.MissingMonths, ", "))
	}
	h.footer(r.Warnings, r.Source)
}

func renderMonthly(h *humanWriter, r *mitma.MonthlyResult) {
	h.page(r.Page)
	for _, x := range r.Rows {
		h.line("  %s | %s | %s km | viajes=%s | viajes_km=%s", x.Mes, x.TipoMovilidad, textOr(x.DistanciaKm), numberOr(x.Viajes), numberOr(x.ViajesKm))
	}
	h.footer(r.Warnings, r.Source)
}

func renderZones(h *humanWriter, r *mitma.ZonesResult) {
	h.page(r.Page)
	for _, z := range r.Rows {
		h.line("  %s | %s | %s | GAU: %s", z.MunicipioMitma, textOr(z.Nombre), z.Level, textOr(z.GauMitma))
		h.line("      INE: %s", strings.Join(z.MunicipiosINE, " "))
		h.line("      Districts: %s", strings.Join(z.DistritosMitma, " "))
	}
	h.footer(r.Warnings, r.Source)
}

func renderOvernight(h *humanWriter, r *mitma.OvernightResult) {
	h.line("Overnight stays on %s", r.Date)
	h.page(r.Page)
	h.line("People in all matching rows: %s", numberOr(r.PersonasSum))
	for _, x := range r.Rows {
		h.line("  residence %s (%s) -> stay %s (%s) | personas=%s", textOr(x.ZonaResidencia), x.ResidenceLevel, textOr(x.ZonaPernoctacion), x.StayLevel, numberOr(x.Personas))
	}
	h.footer(r.Warnings, r.Source)
}

func renderPeople(h *humanWriter, r *mitma.PeopleResult) {
	h.line("People on %s", r.Date)
	h.page(r.Page)
	h.line("People in all matching rows: %s", numberOr(r.PersonasSum))
	for _, x := range r.Rows {
		h.line("  %s | edad %s | %s | viajes %s | personas=%s", textOr(x.ZonaPernoctacion), textOr(x.Edad), textOr(x.Sexo), textOr(x.NumeroViajes), numberOr(x.Personas))
	}
	h.footer(r.Warnings, r.Source)
}
