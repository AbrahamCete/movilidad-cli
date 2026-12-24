// Package mitmatest provides an in-process fake of the MITMA bucket for tests.
package mitmatest

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// Upstream paths served by Server.
const (
	MonthlyPath     = "/estudios_basicos/movilidad_agregada_mensual/datos_agregados.csv"
	ZoneMapPath     = "/zonificacion/relacion_ine_zonificacionMitma.csv"
	ZoneNamesPath   = "/zonificacion/zonificacion_municipios/nombres_municipios.csv"
	OvernightPrefix = "estudios_basicos/por-municipios/pernoctaciones/ficheros-diarios/"
	PeoplePrefix    = "estudios_basicos/por-municipios/personas/ficheros-diarios/"
	OvernightPath   = "/" + OvernightPrefix + "2025-12/20251208_Pernoctaciones_municipios.csv.gz"
	PeoplePath      = "/" + PeoplePrefix + "2024-12/20241231_Personas_dia_municipios.csv.gz"
)

// Bodies copied from the live files (headers, delimiters, line endings, and quirks).
const (
	Monthly = "año|mes|tipo_movilidad|distancia|viajes|viajes_km\n" +
		"2023|09|Interprovinciales|2-10|100.5|1000.25\n" +
		"2023|12|Interprovinciales|2-10|200.5|2000.25\n" +
		"2025|06|Internacional - entradas|>50|300|3000\n" +
		"2025|08|Internacional - entradas|>50|70|700\n" +
		"2025|08|Internacional - entradas|NA|107507.062|True\n" +
		"2025|08|Interprovinciales|2-10|NA|\n"
	ZoneMap = "seccion_ine|distrito_ine|municipio_ine|distrito_mitma|municipio_mitma|gau_mitma\r\n" +
		"0100901001|0100901|01009|01009_AM|01009_AM|01009_AM\r\n" +
		"0101301001|0101301|01013|01009_AM|01009_AM|01009_AM\r\n" +
		"2807901001|2807901|28079|2807901|28079|GAU Madrid\r\n" +
		"2807901002|2807901|28079|2807901|28079|GAU Madrid\r\n" +
		"2807902001|2807902|28079|2807902|28079|GAU Madrid\r\n" +
		"2906701001|2906701|29067|2906701|29067|GAU Málaga\r\n" +
		"3400101001|3400101|34001|34001|34001|34001\r\n" +
		"NA|NA|NA|34070953018|34070953018|34070953018\r\n"
	ZoneNames = "|ID|name\r\n" +
		"0|01009_AM|Asparrena agregacion de municipios\r\n" +
		"1|28079|Madrid\r\n" +
		"2|29067|Málaga\r\n" +
		"3|34070953018|Comunidad de Canicosa de la Sierra y Casarejos\r\n"
	Overnight = "fecha|zona_residencia|zona_pernoctacion|personas\n" +
		"20251208|01001|28079|2.5\n" +
		"20251208|2807901|28079|1000.125\n" +
		"20251208|2807902|28079|NA\n" +
		"20251208|2807901|01009_AM|3\n" +
		"20251208|0306602_AD|01009_AM|0\n" +
		"20251208|28079953001|28079|4\n"
	People = "fecha|zona_pernoctacion|edad|sexo|numero_viajes|personas\n" +
		"20241231|28079|0-25|hombre|0|10.5\n" +
		"20241231|28079|0-25|hombre|2|20\n" +
		"20241231|28079|0-25|hombre|2+|30\n" +
		"20241231|28079|65-100|mujer|2+|NA\n" +
		"20241231|01009_AM|0-25|mujer|1|40\n"
)

// Server is a fake bucket. Set its fields before the first request.
type Server struct {
	*httptest.Server
	Hits   atomic.Int32
	Keys   []string          // object keys returned by listings
	Bodies map[string][]byte // path to raw body
	// Before runs first; it returns true when it has answered the request.
	Before func(w http.ResponseWriter, r *http.Request) bool
}

// New starts a fake bucket with one file of each kind.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{
		Keys: []string{
			OvernightPrefix + "2025-06/20250630_Pernoctaciones_municipios.csv.gz",
			strings.TrimPrefix(OvernightPath, "/"),
			strings.TrimPrefix(PeoplePath, "/"),
		},
		Bodies: map[string][]byte{
			MonthlyPath:   []byte(Monthly),
			ZoneMapPath:   []byte(ZoneMap),
			ZoneNamesPath: []byte(ZoneNames),
			OvernightPath: Gzip(Overnight),
			PeoplePath:    Gzip(People),
		},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.Hits.Add(1)
	if s.Before != nil && s.Before(w, r) {
		return
	}
	if r.URL.Path == "/" && r.URL.Query().Get("list-type") == "2" {
		q := r.URL.Query()
		_, _ = io.WriteString(w, Listing(s.Keys, q.Get("prefix"), q.Get("delimiter")))
		return
	}
	body, ok := s.Bodies[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Last-Modified", "Mon, 23 Feb 2026 09:10:15 GMT")
	_, _ = w.Write(body)
}

// Listing renders a complete S3 ListObjectsV2 page for the keys under prefix.
func Listing(keys []string, prefix, delimiter string) string {
	var contents, folders []string
	for _, k := range keys {
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		if head, _, found := strings.Cut(rest, delimiter); delimiter != "" && found {
			if f := prefix + head + delimiter; !slices.Contains(folders, f) {
				folders = append(folders, f)
			}
			continue
		}
		contents = append(contents, k)
	}
	return ListingPage(prefix, contents, folders, "")
}

// ListingPage renders one page; a non-empty next token marks it as truncated.
func ListingPage(prefix string, keys, folders []string, next string) string {
	var b strings.Builder
	esc := func(s string) string {
		var e bytes.Buffer
		_ = xml.EscapeText(&e, []byte(s))
		return e.String()
	}
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="UTF-8"?>`+"\n"+`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>mitma-movilidad-v2</Name><Prefix>%s</Prefix><KeyCount>%d</KeyCount><IsTruncated>%t</IsTruncated>`, esc(prefix), len(keys)+len(folders), next != "")
	if next != "" {
		fmt.Fprintf(&b, "<NextContinuationToken>%s</NextContinuationToken>", esc(next))
	}
	for _, k := range keys {
		fmt.Fprintf(&b, "<Contents><Key>%s</Key><ETag>&quot;x&quot;</ETag><Size>1</Size></Contents>", esc(k))
	}
	for _, f := range folders {
		fmt.Fprintf(&b, "<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>", esc(f))
	}
	b.WriteString("</ListBucketResult>")
	return b.String()
}

// Gzip compresses s.
func Gzip(s string) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = io.WriteString(zw, s)
	_ = zw.Close()
	return b.Bytes()
}
