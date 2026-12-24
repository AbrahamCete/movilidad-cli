// Package cli implements the movilidad command line.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/AbrahamCete/movilidad-cli/internal/mitma"
	"github.com/AbrahamCete/movilidad-cli/internal/safe"
)

// App encapsulates CLI dependencies for testable execution.
type App struct {
	Version string
	Client  *mitma.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *mitma.Client, in io.Reader, out io.Writer) error
}

// Run executes the CLI command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return a.writeText(ctx, false, usageText)
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "-h", "--help":
		if len(rest) > 0 {
			return a.usageError(ctx, EffectiveHumanFlag(rest), "unexpected argument for "+cmd)
		}
		return a.writeText(ctx, false, usageText)
	case "help":
		return a.runHelp(ctx, rest)
	case "version", "--version":
		return a.runVersion(ctx, rest)
	case "mcp":
		return a.runMCP(ctx, rest)
	case "dates":
		return a.runDates(ctx, rest)
	case "monthly":
		return a.runMonthly(ctx, rest)
	case "zones":
		return a.runZones(ctx, rest)
	case "overnight":
		return a.runOvernight(ctx, rest)
	case "people":
		return a.runPeople(ctx, rest)
	}
	return a.usageError(ctx, EffectiveHumanFlag(args), fmt.Sprintf("unknown command %s (run 'movilidad help' for usage)", safe.QuoteInput(cmd)))
}

func (a *App) usageError(ctx context.Context, human bool, msg string) int {
	return writeError(ctx, a.Stderr, human, &mitma.ValidationError{Message: msg})
}

func (a *App) writeText(ctx context.Context, human bool, text string) int {
	if err := writeBytesContext(ctx, a.Stdout, []byte(text)); err != nil {
		return writeError(ctx, a.Stderr, human, err)
	}
	return ExitOK
}

func (a *App) runHelp(ctx context.Context, args []string) int {
	switch {
	case len(args) == 0:
		return a.writeText(ctx, false, usageText)
	case len(args) > 1:
		return a.usageError(ctx, EffectiveHumanFlag(args), "help accepts at most one command name")
	}
	text, ok := commandHelp[args[0]]
	if !ok {
		return a.usageError(ctx, EffectiveHumanFlag(args), "unknown help topic "+safe.QuoteInput(args[0]))
	}
	return a.writeText(ctx, false, text)
}

func (a *App) runVersion(ctx context.Context, args []string) int {
	c := newCommand("version", args)
	if err := c.parse(args); err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	if c.human {
		return a.writeText(ctx, true, "movilidad-cli "+safe.SanitizeText(a.Version)+"\n")
	}
	if err := writeJSON(ctx, a.Stdout, map[string]string{"name": "movilidad-cli", "version": a.Version}); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

func (a *App) runMCP(ctx context.Context, args []string) int {
	if len(args) > 0 {
		return a.usageError(ctx, EffectiveHumanFlag(args), "mcp does not accept arguments")
	}
	if a.RunMCP == nil {
		return writeError(ctx, a.Stderr, false, errors.New("MCP server runner is not configured"))
	}
	if err := a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout); err != nil {
		return writeError(ctx, a.Stderr, false, err)
	}
	return ExitOK
}

// command declares the flags of one subcommand once and parses them strictly.
type command struct {
	fs        *flag.FlagSet
	boolFlags map[string]bool
	valFlags  map[string]bool
	human     bool
	timeout   time.Duration
	limitRaw  string
	offsetRaw string
	limit     int
	offset    int
}

// newCommand registers --human. The flag starts at its effective value so that parse
// errors already use the requested output mode.
func newCommand(name string, args []string) *command {
	c := &command{fs: flag.NewFlagSet(name, flag.ContinueOnError), boolFlags: map[string]bool{}, valFlags: map[string]bool{}}
	c.fs.SetOutput(io.Discard)
	c.fs.BoolVar(&c.human, "human", EffectiveHumanFlag(args), "")
	c.boolFlags["--human"], c.boolFlags["-human"] = true, true
	return c
}

func (c *command) allow(name string) {
	c.valFlags["--"+name], c.valFlags["-"+name] = true, true
}

func (c *command) text(dst *string, name string) {
	c.fs.StringVar(dst, name, "", "")
	c.allow(name)
}

// network registers --timeout.
func (c *command) network() {
	c.fs.DurationVar(&c.timeout, "timeout", mitma.DefaultTimeout, "")
	c.allow("timeout")
}

// paging registers --limit and --offset.
func (c *command) paging() {
	c.fs.StringVar(&c.limitRaw, "limit", strconv.Itoa(mitma.DefaultLimit), "")
	c.fs.StringVar(&c.offsetRaw, "offset", "0", "")
	c.allow("limit")
	c.allow("offset")
}

func (c *command) parse(args []string) error {
	pos, err := parseFlags(c.fs, args, c.boolFlags, c.valFlags)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return &mitma.ValidationError{Message: fmt.Sprintf("%s does not accept positional arguments (run 'movilidad help %s')", c.fs.Name(), c.fs.Name())}
	}
	if c.valFlags["--timeout"] && c.timeout <= 0 {
		return &mitma.ValidationError{Message: "--timeout must be greater than 0"}
	}
	if c.valFlags["--limit"] {
		if c.limit, err = parseStrictBase10Int(c.limitRaw, "limit"); err != nil {
			return err
		}
		if c.offset, err = parseStrictBase10Int(c.offsetRaw, "offset"); err != nil {
			return err
		}
	}
	return nil
}

// runQuery fetches a result within the command timeout and writes it as JSON or text.
func runQuery[T any](ctx context.Context, a *App, c *command, fetch func(context.Context) (T, error), render func(*humanWriter, T)) int {
	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	res, err := fetch(reqCtx)
	if err == nil {
		if c.human {
			var h humanWriter
			render(&h, res)
			err = writeBytesContext(reqCtx, a.Stdout, h.buf.Bytes())
		} else {
			err = writeJSON(reqCtx, a.Stdout, res)
		}
	}
	if err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	return ExitOK
}

func (a *App) runDates(ctx context.Context, args []string) int {
	var q mitma.DatesQuery
	c := newCommand("dates", args)
	c.network()
	c.text(&q.Dataset, "dataset")
	c.text(&q.Month, "month")
	if err := c.parse(args); err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	return runQuery(ctx, a, c, func(ctx context.Context) (*mitma.DatesResult, error) { return a.Client.Dates(ctx, q) }, renderDates)
}

func (a *App) runMonthly(ctx context.Context, args []string) int {
	var q mitma.MonthlyQuery
	c := newCommand("monthly", args)
	c.network()
	c.paging()
	c.text(&q.From, "from")
	c.text(&q.To, "to")
	c.text(&q.Type, "type")
	c.text(&q.Distance, "distance")
	if err := c.parse(args); err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	q.Limit, q.Offset = c.limit, c.offset
	return runQuery(ctx, a, c, func(ctx context.Context) (*mitma.MonthlyResult, error) { return a.Client.Monthly(ctx, q) }, renderMonthly)
}

func (a *App) runZones(ctx context.Context, args []string) int {
	var q mitma.ZonesQuery
	c := newCommand("zones", args)
	c.network()
	c.paging()
	c.text(&q.Query, "query")
	if err := c.parse(args); err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	q.Limit, q.Offset = c.limit, c.offset
	return runQuery(ctx, a, c, func(ctx context.Context) (*mitma.ZonesResult, error) { return a.Client.Zones(ctx, q) }, renderZones)
}

func (a *App) runOvernight(ctx context.Context, args []string) int {
	var q mitma.OvernightQuery
	c := newCommand("overnight", args)
	c.network()
	c.paging()
	c.text(&q.Date, "date")
	c.text(&q.Zone, "zone")
	c.text(&q.Residence, "residence")
	if err := c.parse(args); err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	if q.Date == "" {
		return a.usageError(ctx, c.human, "--date is required (YYYY-MM-DD)")
	}
	q.Limit, q.Offset = c.limit, c.offset
	return runQuery(ctx, a, c, func(ctx context.Context) (*mitma.OvernightResult, error) { return a.Client.Overnight(ctx, q) }, renderOvernight)
}

func (a *App) runPeople(ctx context.Context, args []string) int {
	var q mitma.PeopleQuery
	c := newCommand("people", args)
	c.network()
	c.paging()
	c.text(&q.Date, "date")
	c.text(&q.Zone, "zone")
	c.text(&q.Age, "age")
	c.text(&q.Sex, "sex")
	c.text(&q.Trips, "trips")
	if err := c.parse(args); err != nil {
		return writeError(ctx, a.Stderr, c.human, err)
	}
	if q.Date == "" {
		return a.usageError(ctx, c.human, "--date is required (YYYY-MM-DD)")
	}
	q.Limit, q.Offset = c.limit, c.offset
	return runQuery(ctx, a, c, func(ctx context.Context) (*mitma.PeopleResult, error) { return a.Client.People(ctx, q) }, renderPeople)
}

const usageText = `movilidad - Spain MITMA open mobility data CLI and read-only stdio MCP server

Usage:
  movilidad <command> [flags]

Commands:
  dates              List the daily files that MITMA really publishes
  monthly            National monthly trips by type and distance band
  zones              Search MITMA zones and their INE codes
  overnight          Overnight stays for one day, by residence and stay zone
  people             People for one day, by zone, age, sex, and number of trips
  mcp                Run the read-only JSON-RPC 2.0 MCP server over stdio
  version            Print the CLI version
  help [command]     Show general or per-command help

Common flags:
  --human            Terminal-safe text with a Source footer (default: JSON)
  --timeout <dur>    Deadline for the whole command (default: 60s)
  --limit <n>        Rows per page, 1..1000 (default: 100); not for dates
  --offset <n>       Matching rows to skip (default: 0); not for dates

Environment:
  MOVILIDAD_BASE_URL Loopback-only override for testing (http://localhost:<port>,
                     127.0.0.1, or [::1]); blank or other values fail with exit code 2.

Attribution (required by the licence):
  Datos abiertos MITMA
  https://movilidad-opendata.mitma.es/LICENCIA%20de%20datos%20abiertos%20del%20MITMA%2020201203.pdf

Exit codes:
  0  Success
  1  Upstream, network, rate-limit (403/429), malformed response, or output error
  2  Invalid arguments or invalid MOVILIDAD_BASE_URL
  3  No file is published for the requested date or month
`

const pagingHelp = "  --limit <n>            Rows per page, 1..1000 (default 100)\n" +
	"  --offset <n>           Matching rows to skip (default 0)\n"

const commonHelp = "  --human                Text output instead of JSON\n" +
	"  --timeout <dur>        Deadline for the whole command (default 60s)\n"

var commandHelp = map[string]string{
	"dates": "Usage: movilidad dates --dataset <overnight|people> [--month YYYY-MM]\n" +
		"List the daily files found in the MITMA bucket. Coverage is not continuous.\n\n" +
		"  --dataset <name>       overnight or people (required)\n" +
		"  --month <YYYY-MM>      Show each date of one month; exit code 3 if it has none\n" + commonHelp,
	"monthly": "Usage: movilidad monthly [--from YYYY-MM] [--to YYYY-MM] [--type <type>] [--distance <band>]\n" +
		"National monthly trips (viajes) and trip-kilometres (viajes_km).\n\n" +
		"  --from, --to <YYYY-MM> Inclusive month range\n" +
		"  --type <type>          " + strings.Join(mitma.MobilityTypeNames, ", ") + "\n" +
		"  --distance <band>      Kilometres: " + strings.Join(mitma.DistanceBands, ", ") + " (quote '>50' in a shell)\n" +
		pagingHelp + commonHelp,
	"zones": "Usage: movilidad zones [--query <text or code>]\n" +
		"Search MITMA municipal zones, with the INE municipalities and districts they contain.\n\n" +
		"  --query <text>         Zone or urban area name (case and accents are ignored), or\n" +
		"                         the first digits of a MITMA or INE code, such as 28 or 01009\n" +
		pagingHelp + commonHelp,
	"overnight": "Usage: movilidad overnight --date YYYY-MM-DD [--zone <id>] [--residence <id>]\n" +
		"People by zone of residence and zone of overnight stay.\n" +
		"Exit code 3 means that MITMA publishes no file for that date; see 'movilidad dates'.\n\n" +
		"  --date <YYYY-MM-DD>    Day to read (required)\n" +
		"  --zone <id>            MITMA zone of the overnight stay, such as 28079 or 01009_AM\n" +
		"  --residence <id>       MITMA zone of residence, such as 2807911; a 5-digit\n" +
		"                         municipality also matches its districts\n" +
		pagingHelp + commonHelp,
	"people": "Usage: movilidad people --date YYYY-MM-DD [--zone <id>] [--age <band>] [--sex <sex>] [--trips <n>]\n" +
		"People by overnight zone, age, sex, and number of trips that day.\n" +
		"Exit code 3 means that MITMA publishes no file for that date; see 'movilidad dates'.\n\n" +
		"  --date <YYYY-MM-DD>    Day to read (required)\n" +
		"  --zone <id>            MITMA zone, such as 28079 or 01009_AM\n" +
		"  --age <band>           " + strings.Join(mitma.AgeBands, ", ") + "\n" +
		"  --sex <sex>            " + strings.Join(mitma.Sexes, ", ") + "\n" +
		"  --trips <n>            " + strings.Join(mitma.TripCounts, ", ") + " (2+ means more than two)\n" +
		pagingHelp + commonHelp,
	"mcp":     "Usage: movilidad mcp\nRun the read-only JSON-RPC 2.0 MCP server over stdin/stdout (one JSON message per line).\n",
	"version": "Usage: movilidad version [--human]\nPrint the CLI version.\n",
	"help":    "Usage: movilidad help [command]\nShow general help or the help of one command.\n",
}
