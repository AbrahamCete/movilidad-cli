package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/AbrahamCete/movilidad-cli/internal/jsonx"
	"github.com/AbrahamCete/movilidad-cli/internal/mitma"
	"github.com/AbrahamCete/movilidad-cli/internal/safe"
)

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func parseObjectNoDuplicateKeys(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("duplicate key")
		}
		if len(fields) >= maxMCPObjectKeys {
			return nil, errors.New("object key limit exceeded")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("unterminated JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing tokens")
	}
	return fields, nil
}

func validateMetaObject(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("_meta must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	if v, ok := fields["progressToken"]; ok && !isValidProgressToken(v) {
		return errors.New("_meta.progressToken must be a string or integer")
	}
	return nil
}

func isValidProgressToken(raw json.RawMessage) bool {
	tv := trimJSONWhitespace(raw)
	if len(tv) == 0 {
		return false
	}
	if tv[0] == '"' {
		if jsonx.HasUnpairedSurrogateEscape(tv) {
			return false
		}
		var s string
		return json.Unmarshal(tv, &s) == nil
	}
	if (tv[0] >= '0' && tv[0] <= '9') || tv[0] == '-' {
		_, err := jsonx.ParseExactJSONInt64(tv)
		return err == nil
	}
	return false
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		if k != "_meta" {
			return errors.New("unexpected parameter")
		}
		if err := validateMetaObject(v); err != nil {
			return err
		}
	}
	return nil
}

func validateToolsListParams(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		switch k {
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return err
			}
		case "cursor":
			s, err := decodeString(v, "cursor")
			if err != nil {
				return errors.New("cursor must be a string")
			}
			if s != "" {
				return errors.New("invalid cursor: tools/list does not support pagination")
			}
		default:
			return errors.New("unexpected parameter")
		}
	}
	return nil
}

func validateClientCapabilities(raw json.RawMessage) error {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("capabilities must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	if rawRoots, ok := fields["roots"]; ok {
		tr := trimJSONWhitespace(rawRoots)
		if len(tr) == 0 || tr[0] != '{' {
			return errors.New("capabilities.roots must be a JSON object")
		}
		rootsFields, err := parseObjectNoDuplicateKeys(tr)
		if err != nil {
			return fmt.Errorf("capabilities.roots: %w", err)
		}
		if rawLC, okLC := rootsFields["listChanged"]; okLC {
			tlc := trimJSONWhitespace(rawLC)
			if !bytes.Equal(tlc, []byte("true")) && !bytes.Equal(tlc, []byte("false")) {
				return errors.New("capabilities.roots.listChanged must be a boolean")
			}
		}
	}
	for _, key := range []string{"sampling", "elicitation", "experimental"} {
		if rawVal, ok := fields[key]; ok {
			tv := trimJSONWhitespace(rawVal)
			if len(tv) == 0 || tv[0] != '{' {
				return fmt.Errorf("capabilities.%s must be a JSON object", key)
			}
		}
	}
	return nil
}

func handleInitialize(id json.RawMessage, version string, rawParams json.RawMessage, hasParams bool) (rpcResponse, bool) {
	if !hasParams {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: params object is required"}}, false
	}
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: expected JSON object"}}, false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	if rawMeta, ok := fields["_meta"]; ok {
		if err := validateMetaObject(rawMeta); err != nil {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
		}
	}
	rawProto, okProto := fields["protocolVersion"]
	if !okProto {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	protoReq, err := decodeString(rawProto, "protocolVersion")
	if err != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	if !okCaps {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	if err := validateClientCapabilities(rawCaps); err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	trimmedClient := trimJSONWhitespace(rawClient)
	if !okClient || len(trimmedClient) == 0 || trimmedClient[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	clientFields, err := parseObjectNoDuplicateKeys(trimmedClient)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	rn, okN := clientFields["name"]
	if !okN {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	clientName, err := decodeString(rn, "clientInfo.name")
	if err != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}
	rv, okV := clientFields["version"]
	if !okV {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}
	clientVer, err := decodeString(rv, "clientInfo.version")
	if err != nil || strings.TrimSpace(clientVer) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.version must be a non-empty string"}}, false
	}
	proto := defaultProtocolVersion
	if supportedProtocolVersions[protoReq] {
		proto = protoReq
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "movilidad-cli", "version": version},
		},
	}, true
}

type props = map[string]any

func objectSchema(required []string, properties props) map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             required,
		"properties":           properties,
	}
}

func stringProp(pattern, description string) props {
	return props{"type": "string", "pattern": pattern, "description": description}
}

func enumProp(values []string, description string) props {
	return props{"type": "string", "enum": values, "description": description}
}

// withPaging adds the shared limit and offset arguments.
func withPaging(p props) props {
	p["limit"] = props{"type": "integer", "minimum": 1, "maximum": mitma.MaxLimit, "description": fmt.Sprintf("Rows per page (default %d).", mitma.DefaultLimit)}
	p["offset"] = props{"type": "integer", "minimum": 0, "maximum": mitma.MaxOffset, "description": "Matching rows to skip (default 0). Pass next_offset from the previous page."}
	return p
}

func listTools() []toolDefinition {
	ro := toolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: true}
	const caveats = " Read the warnings array: it reports gaps, method changes, and missing values. Missing cells are null, never 0."
	dateProp := stringProp(mitma.DatePattern, "Day to read, YYYY-MM-DD. It must appear in movilidad_list_dates.")
	return []toolDefinition{
		{
			Name:        "movilidad_list_dates",
			Description: "List the days for which MITMA (Spain's transport ministry) really publishes daily files. Coverage is not continuous, above all after June 2025, so call this before movilidad_overnight_stays or movilidad_daily_people. Without month it returns counts per month; with month it returns each date.",
			InputSchema: objectSchema([]string{"dataset"}, props{
				"dataset": enumProp(mitma.Datasets, "overnight (for movilidad_overnight_stays) or people (for movilidad_daily_people)."),
				"month":   stringProp(mitma.MonthPattern, "Optional month, YYYY-MM."),
			}),
			Annotations: ro,
		},
		{
			Name:        "movilidad_monthly_aggregates",
			Description: "National monthly trips (viajes) and trip-kilometres (viajes_km) in Spain by mobility type and distance band, from MITMA mobile phone data since 2022." + caveats,
			InputSchema: objectSchema([]string{}, withPaging(props{
				"from":     stringProp(mitma.MonthPattern, "Optional first month, YYYY-MM."),
				"to":       stringProp(mitma.MonthPattern, "Optional last month, YYYY-MM."),
				"type":     enumProp(mitma.MobilityTypeNames, "Optional mobility type."),
				"distance": enumProp(mitma.DistanceBands, "Optional distance band in kilometres."),
			})),
			Annotations: ro,
		},
		{
			Name:        "movilidad_search_zones",
			Description: "Find MITMA municipal zone IDs by name or code, with the INE municipalities and MITMA districts in each zone. Use it to get the zone argument of the other tools: small municipalities are grouped into zones such as 01009_AM.",
			InputSchema: objectSchema([]string{}, withPaging(props{
				"query": props{"type": "string", "minLength": 1, "maxLength": mitma.MaxQueryLength, "description": "Zone or urban area name (case and accents are ignored), or the first digits of a MITMA or INE code, such as 28 or 01009. Omit it to list every zone."},
			})),
			Annotations: ro,
		},
		{
			Name:        "movilidad_overnight_stays",
			Description: "Estimated people by zone of residence and zone of overnight stay in Spain for one day. personas_sum covers all matching rows, not only the page. Returns a not_found tool error when MITMA publishes no file for that day." + caveats,
			InputSchema: objectSchema([]string{"date"}, withPaging(props{
				"date":      dateProp,
				"zone":      stringProp(mitma.StayZonePattern, "Optional MITMA zone of the overnight stay, such as 28079 or 01009_AM."),
				"residence": stringProp(mitma.ResidenceZonePattern, "Optional MITMA zone of residence, such as 2807911. A 5-digit municipality also matches its districts."),
			})),
			Annotations: ro,
		},
		{
			Name:        "movilidad_daily_people",
			Description: "Estimated people in Spain by overnight zone, age, sex, and number of trips for one day. personas_sum covers all matching rows, not only the page. Returns a not_found tool error when MITMA publishes no file for that day." + caveats,
			InputSchema: objectSchema([]string{"date"}, withPaging(props{
				"date":  dateProp,
				"zone":  stringProp(mitma.StayZonePattern, "Optional MITMA zone, such as 28079 or 01009_AM."),
				"age":   enumProp(mitma.AgeBands, "Optional age band."),
				"sex":   enumProp(mitma.Sexes, "Optional sex: hombre (man) or mujer (woman)."),
				"trips": enumProp(mitma.TripCounts, "Optional number of trips that day; 2+ means more than two."),
			})),
			Annotations: ro,
		},
	}
}

func parseStrictArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return nil, err
	}
	for k, v := range fields {
		if !allowed[k] {
			return nil, errors.New("unknown argument")
		}
		if bytes.Equal(trimJSONWhitespace(v), []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", k)
		}
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, name string) (string, error) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	if jsonx.HasUnpairedSurrogateEscape(trimmed) {
		return "", fmt.Errorf("argument %q contains an unpaired UTF-16 surrogate escape", name)
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

func decodeIntegral(raw json.RawMessage, name string, minVal, maxVal int) (int, error) {
	trimmed := trimJSONWhitespace(raw)
	n, err := jsonx.ParseExactJSONInt64(trimmed)
	if err != nil {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if n < int64(minVal) || n > int64(maxVal) {
		return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
	}
	return int(n), nil
}

func invalidParamsError(id json.RawMessage, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: boundErrorMessage("invalid arguments: " + msg)}}
}

type boundedRawBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedRawBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.limit {
		return 0, errFrameTooLarge
	}
	return b.buf.Write(p)
}

// responseTooLarge is the short tool error that replaces an oversized result.
func responseTooLarge(id json.RawMessage, maxBytes int) rpcResponse {
	text := fmt.Sprintf(`{"error":{"code":"response_too_large","message":"response exceeded %d-byte output limit; retry with a smaller limit or a narrower filter"}}`, maxBytes)
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: toolCallResult{Content: []toolContent{{Type: "text", Text: text}}, IsError: true}}
}

// toolJSONResponse encodes tool results as compact JSON inside content[0].text with bounded
// intermediate buffering so oversized payloads abort immediately at maxResponseBytes.
func toolJSONResponse(id json.RawMessage, payload any, isError bool, maxBytes int) rpcResponse {
	if maxBytes <= 0 {
		maxBytes = maxResponseFrameBytes
	}
	bb := &boundedRawBuffer{limit: maxBytes}
	enc := json.NewEncoder(bb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		if errors.Is(err, errFrameTooLarge) {
			return responseTooLarge(id, maxBytes)
		}
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "failed to encode tool response"}}
	}
	text := strings.TrimSuffix(bb.buf.String(), "\n")
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: toolCallResult{
			Content: []toolContent{{Type: "text", Text: text}},
			IsError: isError,
		},
	}
}

func mapDomainError(id json.RawMessage, err error, maxBytes int) rpcResponse {
	var valErr *mitma.ValidationError
	if errors.As(err, &valErr) {
		return invalidParamsError(id, valErr.Message)
	}
	var nfErr *mitma.NotFoundError
	if errors.As(err, &nfErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "not_found",
				"message": safe.BoundRedacted(nfErr.Message, 512),
			},
		}, true, maxBytes)
	}
	var upErr *mitma.UpstreamError
	if errors.As(err, &upErr) {
		code := "upstream_error"
		if upErr.Blocked {
			code = "rate_limited"
		}
		errObj := map[string]any{
			"code":    code,
			"message": safe.BoundRedacted(upErr.Message, 512),
		}
		if upErr.StatusCode > 0 {
			errObj["status_code"] = upErr.StatusCode
		}
		if upErr.RetryAfter != "" {
			errObj["retry_after"] = safe.BoundRedacted(upErr.RetryAfter, 64)
		}
		return toolJSONResponse(id, map[string]any{"error": errObj}, true, maxBytes)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "timeout",
				"message": "request timed out",
			},
		}, true, maxBytes)
	}
	return toolJSONResponse(id, map[string]any{
		"error": map[string]any{
			"code":    "internal_error",
			"message": safe.BoundRedacted(err.Error(), 512),
		},
	}, true, maxBytes)
}

func handleToolCall(ctx context.Context, client *mitma.Client, id json.RawMessage, rawParams json.RawMessage, maxBytes int) rpcResponse {
	trimmed := trimJSONWhitespace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: expected JSON object"}}
	}
	topFields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
	}
	var (
		name    string
		rawArgs json.RawMessage
		hasName bool
		hasArgs bool
	)
	for k, v := range topFields {
		switch k {
		case "name":
			s, err := decodeString(v, "name")
			if err != nil || strings.TrimSpace(s) == "" || !utf8.ValidString(s) {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
			}
			name, hasName = s, true
		case "arguments":
			rawArgs, hasArgs = v, true
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
			}
		default:
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: unexpected parameter"}}
		}
	}
	if !hasName {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name is required"}}
	}
	if !hasArgs {
		rawArgs = json.RawMessage(`{}`)
	}
	if trimmedArgs := trimJSONWhitespace(rawArgs); len(trimmedArgs) == 0 || trimmedArgs[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: arguments must be a JSON object"}}
	}
	call, ok := toolHandlers[name]
	if !ok {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: unknown tool"}}
	}
	res, err := call(ctx, client, rawArgs)
	if err != nil {
		return mapDomainError(id, err, maxBytes)
	}
	return toolJSONResponse(id, res, false, maxBytes)
}

// toolHandlers decode their arguments strictly and then query the client, which validates
// values before any network I/O.
var toolHandlers = map[string]func(context.Context, *mitma.Client, json.RawMessage) (any, error){
	"movilidad_list_dates": func(ctx context.Context, c *mitma.Client, raw json.RawMessage) (any, error) {
		var q mitma.DatesQuery
		if err := decodeArgs(raw, textArgs{"dataset": &q.Dataset, "month": &q.Month}, nil, nil); err != nil {
			return nil, err
		}
		return c.Dates(ctx, q)
	},
	"movilidad_monthly_aggregates": func(ctx context.Context, c *mitma.Client, raw json.RawMessage) (any, error) {
		var q mitma.MonthlyQuery
		if err := decodeArgs(raw, textArgs{"from": &q.From, "to": &q.To, "type": &q.Type, "distance": &q.Distance}, &q.Limit, &q.Offset); err != nil {
			return nil, err
		}
		return c.Monthly(ctx, q)
	},
	"movilidad_search_zones": func(ctx context.Context, c *mitma.Client, raw json.RawMessage) (any, error) {
		var q mitma.ZonesQuery
		if err := decodeArgs(raw, textArgs{"query": &q.Query}, &q.Limit, &q.Offset); err != nil {
			return nil, err
		}
		return c.Zones(ctx, q)
	},
	"movilidad_overnight_stays": func(ctx context.Context, c *mitma.Client, raw json.RawMessage) (any, error) {
		var q mitma.OvernightQuery
		if err := decodeArgs(raw, textArgs{"date": &q.Date, "zone": &q.Zone, "residence": &q.Residence}, &q.Limit, &q.Offset); err != nil {
			return nil, err
		}
		return c.Overnight(ctx, q)
	},
	"movilidad_daily_people": func(ctx context.Context, c *mitma.Client, raw json.RawMessage) (any, error) {
		var q mitma.PeopleQuery
		if err := decodeArgs(raw, textArgs{"date": &q.Date, "zone": &q.Zone, "age": &q.Age, "sex": &q.Sex, "trips": &q.Trips}, &q.Limit, &q.Offset); err != nil {
			return nil, err
		}
		return c.People(ctx, q)
	},
}

type textArgs map[string]*string

// decodeArgs fills string and paging arguments. It rejects unknown, null, empty, and
// wrongly typed values. A nil limit means that the tool has no paging.
func decodeArgs(raw json.RawMessage, texts textArgs, limit, offset *int) error {
	allowed := map[string]bool{"limit": limit != nil, "offset": offset != nil}
	for name := range texts {
		allowed[name] = true
	}
	args, err := parseStrictArgs(raw, allowed)
	if err != nil {
		return &mitma.ValidationError{Message: err.Error()}
	}
	for name, dst := range texts {
		v, ok := args[name]
		if !ok {
			continue
		}
		if *dst, err = decodeString(v, name); err != nil {
			return &mitma.ValidationError{Message: err.Error()}
		}
		if safe.HasInvalidInput(*dst) || safe.IsEffectivelyEmpty(*dst) {
			return &mitma.ValidationError{Message: fmt.Sprintf("argument %q must be visible text without control or BiDi characters", name)}
		}
	}
	if limit == nil {
		return nil
	}
	*limit = mitma.DefaultLimit
	if v, ok := args["limit"]; ok {
		if *limit, err = decodeIntegral(v, "limit", 1, mitma.MaxLimit); err != nil {
			return &mitma.ValidationError{Message: err.Error()}
		}
	}
	if v, ok := args["offset"]; ok {
		if *offset, err = decodeIntegral(v, "offset", 0, mitma.MaxOffset); err != nil {
			return &mitma.ValidationError{Message: err.Error()}
		}
	}
	return nil
}

func parseCancelledNotificationParams(raw json.RawMessage) (string, bool) {
	trimmed := trimJSONWhitespace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return "", false
	}
	var reqIDRaw json.RawMessage
	var hasReqID bool
	for k, v := range fields {
		switch k {
		case "requestId":
			reqIDRaw = v
			hasReqID = true
		case "reason":
			if _, err := decodeString(v, "reason"); err != nil {
				return "", false
			}
		case "_meta":
			if err := validateMetaObject(v); err != nil {
				return "", false
			}
		default:
			return "", false
		}
	}
	if !hasReqID {
		return "", false
	}
	return canonicalRequestID(reqIDRaw)
}
