package mitma

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/AbrahamCete/movilidad-cli/internal/safe"
)

// Pagination and text bounds shared by the CLI and the MCP schemas.
const (
	DefaultLimit   = 100
	MaxLimit       = 1000
	MaxOffset      = 10_000_000
	MaxQueryLength = 100
)

// Patterns shared by validation and the MCP schemas.
const (
	DatePattern          = `^[0-9]{4}-[0-9]{2}-[0-9]{2}$`
	MonthPattern         = `^[0-9]{4}-[0-9]{2}$`
	StayZonePattern      = `^([0-9]{5}(_AM)?|[0-9]{11})$`
	ResidenceZonePattern = `^([0-9]{5}(_AM)?|[0-9]{7}(_AD)?|[0-9]{11})$`
)

var (
	stayZoneRe      = regexp.MustCompile(StayZonePattern)
	residenceZoneRe = regexp.MustCompile(ResidenceZonePattern)

	// Datasets lists the values accepted by Dates.
	Datasets = []string{DatasetOvernight, DatasetPeople}
	// MobilityTypes maps the accepted slugs to the exact upstream labels.
	MobilityTypes = map[string]string{
		"interprovincial":        "Interprovinciales",
		"intraprovincial":        "Intraprovinciales",
		"international-inbound":  "Internacional - entradas",
		"international-outbound": "Internacional - salidas",
	}
	// MobilityTypeNames lists the MobilityTypes slugs in display order.
	MobilityTypeNames = []string{"interprovincial", "intraprovincial", "international-inbound", "international-outbound"}
	// DistanceBands lists the upstream distance bands in kilometres.
	DistanceBands = []string{"0.5-2", "2-10", "10-50", ">50"}
	// AgeBands lists the upstream age bands.
	AgeBands = []string{"0-25", "25-45", "45-65", "65-100"}
	// Sexes lists the upstream sex values.
	Sexes = []string{"hombre", "mujer"}
	// TripCounts lists the upstream trip-count groups ("2+" means more than two).
	TripCounts = []string{"0", "1", "2", "2+"}
)

// ValidateDate requires a strict YYYY-MM-DD calendar date.
func ValidateDate(s string) error {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil || t.Format(time.DateOnly) != s || t.Year() < 1 {
		return &ValidationError{Message: "date must be a valid calendar date in YYYY-MM-DD format"}
	}
	return nil
}

func validMonth(s string) bool {
	t, err := time.Parse("2006-01", s)
	return err == nil && t.Format("2006-01") == s && t.Year() >= 1
}

func validateMonth(name, s string) error {
	if s != "" && !validMonth(s) {
		return &ValidationError{Message: name + " must be a valid month in YYYY-MM format"}
	}
	return nil
}

func validateEnum(name, value string, allowed []string) error {
	if value != "" && !slices.Contains(allowed, value) {
		return &ValidationError{Message: fmt.Sprintf("%s must be one of: %s", name, strings.Join(allowed, ", "))}
	}
	return nil
}

func validatePage(limit, offset int) error {
	if limit < 1 || limit > MaxLimit {
		return &ValidationError{Message: fmt.Sprintf("limit must be between 1 and %d", MaxLimit)}
	}
	if offset < 0 || offset > MaxOffset {
		return &ValidationError{Message: fmt.Sprintf("offset must be between 0 and %d", MaxOffset)}
	}
	return nil
}

func validateStayZone(zone string) error {
	if zone != "" && !stayZoneRe.MatchString(zone) {
		return &ValidationError{Message: "zone must be a MITMA municipal zone ID such as 28079 or 01009_AM (see the zones command)"}
	}
	return nil
}

// Validate checks the query before any network I/O.
func (q DatesQuery) Validate() error {
	if q.Dataset == "" {
		return &ValidationError{Message: "dataset is required (overnight or people)"}
	}
	if err := validateEnum("dataset", q.Dataset, Datasets); err != nil {
		return err
	}
	return validateMonth("month", q.Month)
}

// Validate checks the query before any network I/O.
func (q MonthlyQuery) Validate() error {
	if err := validateMonth("from", q.From); err != nil {
		return err
	}
	if err := validateMonth("to", q.To); err != nil {
		return err
	}
	if q.From != "" && q.To != "" && q.To < q.From {
		return &ValidationError{Message: "to must not be earlier than from"}
	}
	if err := validateEnum("type", q.Type, MobilityTypeNames); err != nil {
		return err
	}
	if err := validateEnum("distance", q.Distance, DistanceBands); err != nil {
		return err
	}
	return validatePage(q.Limit, q.Offset)
}

// Validate checks the query before any network I/O.
func (q ZonesQuery) Validate() error {
	if q.Query != "" {
		if safe.HasInvalidInput(q.Query) {
			return &ValidationError{Message: "query contains invalid UTF-8, control, or BiDi characters"}
		}
		if foldText(q.Query) == "" {
			return &ValidationError{Message: "query must contain visible text"}
		}
		if len([]rune(q.Query)) > MaxQueryLength {
			return &ValidationError{Message: fmt.Sprintf("query exceeds %d characters", MaxQueryLength)}
		}
	}
	return validatePage(q.Limit, q.Offset)
}

// Validate checks the query before any network I/O.
func (q OvernightQuery) Validate() error {
	if err := ValidateDate(q.Date); err != nil {
		return err
	}
	if err := validateStayZone(q.Zone); err != nil {
		return err
	}
	if q.Residence != "" && !residenceZoneRe.MatchString(q.Residence) {
		return &ValidationError{Message: "residence must be a MITMA zone ID such as 28079, 2807911, or 01009_AM (see the zones command)"}
	}
	return validatePage(q.Limit, q.Offset)
}

// Validate checks the query before any network I/O.
func (q PeopleQuery) Validate() error {
	if err := ValidateDate(q.Date); err != nil {
		return err
	}
	if err := validateStayZone(q.Zone); err != nil {
		return err
	}
	if err := validateEnum("age", q.Age, AgeBands); err != nil {
		return err
	}
	if err := validateEnum("sex", q.Sex, Sexes); err != nil {
		return err
	}
	if err := validateEnum("trips", q.Trips, TripCounts); err != nil {
		return err
	}
	return validatePage(q.Limit, q.Offset)
}

var latinFold = strings.NewReplacer(
	"á", "a", "à", "a", "â", "a", "ä", "a", "ã", "a",
	"é", "e", "è", "e", "ê", "e", "ë", "e",
	"í", "i", "ì", "i", "î", "i", "ï", "i",
	"ó", "o", "ò", "o", "ô", "o", "ö", "o", "õ", "o",
	"ú", "u", "ù", "u", "û", "u", "ü", "u",
	"ñ", "n", "ç", "c", "·", "", "’", "'",
)

// foldText lowercases, removes Latin diacritics (precomposed or combining), straightens
// apostrophes, and collapses whitespace so that "Málaga" and "MALAGA" compare equal.
func foldText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	return strings.Join(strings.Fields(latinFold.Replace(s)), " ")
}
