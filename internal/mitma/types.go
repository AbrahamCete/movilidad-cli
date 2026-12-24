// Package mitma implements a hardened, strictly read-only client for the MITMA open
// mobility data bucket (movilidad-opendata.mitma.es).
package mitma

import "time"

const (
	// DefaultBaseURL is the official MITMA open mobility data origin.
	DefaultBaseURL = "https://movilidad-opendata.mitma.es"

	// DefaultTimeout bounds one command or tool call.
	DefaultTimeout = 60 * time.Second

	// UserAgent is the honest descriptive User-Agent sent with every request.
	UserAgent = "movilidad-cli/0.1 (+https://github.com/AbrahamCete/movilidad-cli)"

	// AttributionText is the text required by the MITMA open data licence.
	AttributionText = "Datos abiertos MITMA"
	// LicenseURL is the MITMA open data licence.
	LicenseURL = "https://movilidad-opendata.mitma.es/LICENCIA%20de%20datos%20abiertos%20del%20MITMA%2020201203.pdf"

	// TransportLocalLoopbackOverride marks responses obtained through MOVILIDAD_BASE_URL.
	TransportLocalLoopbackOverride = "local_loopback_override"
)

// Upstream object paths.
const (
	monthlyPath     = "/estudios_basicos/movilidad_agregada_mensual/datos_agregados.csv"
	zoneMapPath     = "/zonificacion/relacion_ine_zonificacionMitma.csv"
	zoneNamesPath   = "/zonificacion/zonificacion_municipios/nombres_municipios.csv"
	overnightPrefix = "estudios_basicos/por-municipios/pernoctaciones/ficheros-diarios/"
	peoplePrefix    = "estudios_basicos/por-municipios/personas/ficheros-diarios/"
	overnightSuffix = "_Pernoctaciones_municipios.csv.gz"
	peopleSuffix    = "_Personas_dia_municipios.csv.gz"
)

// Dataset names accepted by Dates.
const (
	DatasetOvernight = "overnight"
	DatasetPeople    = "people"
)

// Source exposes provenance and licence attribution for every response.
type Source struct {
	Provider     string   `json:"provider"`
	Dataset      string   `json:"dataset"`
	Attribution  string   `json:"attribution"`
	License      string   `json:"license"`
	URLs         []string `json:"urls"`
	LastModified *string  `json:"last_modified"`
	RetrievedAt  string   `json:"retrieved_at"`
	Cached       bool     `json:"cached"`
	Transport    string   `json:"transport,omitempty"`
}

// Warning is a structured data-quality caveat.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Page describes the returned slice of all matching rows.
type Page struct {
	TotalMatched int  `json:"total_matched"`
	Offset       int  `json:"offset"`
	Limit        int  `json:"limit"`
	Returned     int  `json:"returned"`
	NextOffset   *int `json:"next_offset"`
}

// DatesQuery selects a dataset and, optionally, one month.
type DatesQuery struct {
	Dataset string
	Month   string // YYYY-MM or empty
}

// MonthCoverage reports how many daily files exist for a month.
type MonthCoverage struct {
	Month        string   `json:"month"`
	Files        int      `json:"files"`
	CalendarDays int      `json:"calendar_days"`
	Complete     bool     `json:"complete"`
	Dates        []string `json:"dates,omitempty"`
}

// DatesResult lists the dates that really exist upstream.
type DatesResult struct {
	Dataset       string          `json:"dataset"`
	Month         string          `json:"month,omitempty"`
	Files         int             `json:"files"`
	FirstDate     string          `json:"first_date"`
	LastDate      string          `json:"last_date"`
	Months        []MonthCoverage `json:"months"`
	MissingMonths []string        `json:"missing_months"`
	Warnings      []Warning       `json:"warnings"`
	Source        Source          `json:"source"`
}

// MonthlyQuery filters the monthly aggregates.
type MonthlyQuery struct {
	From     string // YYYY-MM or empty
	To       string // YYYY-MM or empty
	Type     string // slug from MobilityTypes or empty
	Distance string // value from DistanceBands or empty
	Limit    int
	Offset   int
}

// MonthlyRow is one monthly aggregate. Missing or unreadable cells are nil, never zero.
type MonthlyRow struct {
	Mes           string   `json:"mes"`
	TipoMovilidad string   `json:"tipo_movilidad"`
	DistanciaKm   *string  `json:"distancia_km"`
	Viajes        *float64 `json:"viajes"`
	ViajesKm      *float64 `json:"viajes_km"`
}

// MonthlyResult is a page of monthly aggregates.
type MonthlyResult struct {
	Page
	Rows          []MonthlyRow `json:"rows"`
	FirstMonth    string       `json:"first_month"`
	LastMonth     string       `json:"last_month"`
	MissingMonths []string     `json:"missing_months"`
	Warnings      []Warning    `json:"warnings"`
	Source        Source       `json:"source"`
}

// ZonesQuery searches the zoning catalogue.
type ZonesQuery struct {
	Query  string // name text, or a numeric/MITMA code; empty lists everything
	Limit  int
	Offset int
}

// Zone is one MITMA municipal zone with the INE codes and districts it groups.
type Zone struct {
	MunicipioMitma    string   `json:"municipio_mitma"`
	Nombre            *string  `json:"nombre"`
	Level             string   `json:"level"`
	GauMitma          *string  `json:"gau_mitma"`
	MunicipiosINE     []string `json:"municipios_ine"`
	DistritosMitma    []string `json:"distritos_mitma"`
	SeccionesCensales int      `json:"secciones_censales"`
}

// ZonesResult is a page of zones.
type ZonesResult struct {
	Page
	Rows     []Zone    `json:"rows"`
	Warnings []Warning `json:"warnings"`
	Source   Source    `json:"source"`
}

// OvernightQuery filters one day of overnight stays.
type OvernightQuery struct {
	Date      string // YYYY-MM-DD
	Zone      string // zone of the overnight stay
	Residence string // zone of residence
	Limit     int
	Offset    int
}

// OvernightRow is one residence/stay pair.
type OvernightRow struct {
	ZonaResidencia   *string  `json:"zona_residencia"`
	ResidenceLevel   string   `json:"residence_level"`
	ZonaPernoctacion *string  `json:"zona_pernoctacion"`
	StayLevel        string   `json:"stay_level"`
	Personas         *float64 `json:"personas"`
}

// OvernightResult is a page of overnight stays.
type OvernightResult struct {
	Date string `json:"date"`
	Page
	PersonasSum *float64       `json:"personas_sum"`
	Rows        []OvernightRow `json:"rows"`
	Warnings    []Warning      `json:"warnings"`
	Source      Source         `json:"source"`
}

// PeopleQuery filters one day of people by trips made.
type PeopleQuery struct {
	Date   string // YYYY-MM-DD
	Zone   string
	Age    string
	Sex    string
	Trips  string
	Limit  int
	Offset int
}

// PeopleRow is one zone/age/sex/trip-count group.
type PeopleRow struct {
	ZonaPernoctacion *string  `json:"zona_pernoctacion"`
	Edad             *string  `json:"edad"`
	Sexo             *string  `json:"sexo"`
	NumeroViajes     *string  `json:"numero_viajes"`
	Personas         *float64 `json:"personas"`
}

// PeopleResult is a page of people groups.
type PeopleResult struct {
	Date string `json:"date"`
	Page
	PersonasSum *float64    `json:"personas_sum"`
	Rows        []PeopleRow `json:"rows"`
	Warnings    []Warning   `json:"warnings"`
	Source      Source      `json:"source"`
}

// ValidationError indicates invalid CLI/MCP input or configuration (exit code 2).
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError indicates that no file is published for the request (exit code 3).
type NotFoundError struct{ Message string }

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError indicates an upstream, network, or response failure (exit code 1).
type UpstreamError struct {
	StatusCode int
	Blocked    bool
	RetryAfter string
	Message    string
}

func (e *UpstreamError) Error() string { return e.Message }
