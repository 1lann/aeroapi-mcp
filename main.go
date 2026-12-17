// aeroapi-mcp: a tiny MCP server that looks up flights through FlightAware AeroAPI.
//
// One tool, get_flight, calls GET /flights/{ident} and returns AeroAPI's JSON as is, so
// every field (terminals, gates, scheduled/estimated/actual times, aircraft, delays, ...)
// is there for the model to use.
//
// The server holds no secrets: the client's own AeroAPI key is the token, and it's forwarded
// to AeroAPI as x-apikey on each call. It's taken from either
//   - the URL path /mcp/<aeroapi key>          (for claude.ai custom connectors, which only take a URL)
//   - Authorization: Bearer <aeroapi key> on /mcp (for clients that let you set headers)
//
// A wrong key only fails when AeroAPI rejects it. Every other path is a 404, apart from /healthz.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultBaseURL = "https://aeroapi.flightaware.com/aeroapi"
	maxBody        = 1 << 20 // bytes of AeroAPI response returned to the model
	maxPages       = 5       // AeroAPI bills per page, so cap what one call can spend
)

var addr = flag.String("addr", "127.0.0.1:8080", "listen address (the image uses :8080)")

type GetFlightArgs struct {
	Ident     string `json:"ident" jsonschema:"flight ident (ICAO preferred, e.g. UAL4 or QFA12; IATA like UA4 also works), aircraft registration (e.g. N123HQ), or an fa_flight_id"`
	IdentType string `json:"ident_type,omitempty" jsonschema:"optional: designator, registration or fa_flight_id, to say how ident should be read"`
	Start     string `json:"start,omitempty" jsonschema:"optional inclusive lower bound on scheduled departure, ISO 8601 date or datetime in UTC (e.g. 2026-12-18 or 2026-12-18T00:00:00Z); at most 10 days in the past and 2 days in the future"`
	End       string `json:"end,omitempty" jsonschema:"optional exclusive upper bound on scheduled departure, same format and limits as start"`
	MaxPages  int    `json:"max_pages,omitempty" jsonschema:"pages of results to fetch (default 1, max 5); each page is billed separately"`
	Cursor    string `json:"cursor,omitempty" jsonschema:"optional cursor from a previous response's links.next, to fetch the next page"`
}

const toolDesc = "Look up a flight in FlightAware AeroAPI (GET /flights/{ident}) and return AeroAPI's full JSON response. " +
	"Each entry in `flights` has every field AeroAPI knows, including terminal_origin, gate_origin, terminal_destination, " +
	"gate_destination, baggage_claim, scheduled_out/estimated_out/actual_out (gate departure), scheduled_off/estimated_off/actual_off " +
	"(takeoff), the matching _on/_in arrival times, departure_delay, arrival_delay, status, cancelled, diverted, aircraft_type, " +
	"registration, codeshares, route_distance, and origin/destination airport details with their timezones. " +
	"All times are UTC. Without start/end it returns roughly the last 10 days plus the next 2 days of that ident, newest first; " +
	"AeroAPI only has flights up to about 2 days ahead, and terminals and gates usually appear only a day or two before departure. " +
	"Prefer ICAO idents (UAL4 rather than UA4) to avoid ambiguity."

type upstream struct {
	baseURL string
	client  *http.Client
}

// server is one request's view of AeroAPI, carrying that request's key.
type server struct {
	*upstream
	key string
}

func (s *server) getFlight(ctx context.Context, _ *mcp.CallToolRequest, args GetFlightArgs) (*mcp.CallToolResult, any, error) {
	ident := strings.TrimSpace(args.Ident)
	if ident == "" {
		return errResult("ident is required"), nil, nil
	}

	q := url.Values{}
	for k, v := range map[string]string{"ident_type": args.IdentType, "start": args.Start, "end": args.End, "cursor": args.Cursor} {
		if v = strings.TrimSpace(v); v != "" {
			q.Set(k, v)
		}
	}
	if args.MaxPages > 1 {
		q.Set("max_pages", strconv.Itoa(min(args.MaxPages, maxPages)))
	}

	u := s.baseURL + "/flights/" + url.PathEscape(ident)
	if len(q) > 0 {
		u += "?" + q.Encode()
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("x-apikey", s.key)
	req.Header.Set("Accept", "application/json")

	start := time.Now()
	resp, err := s.client.Do(req)
	if err != nil {
		log.Printf("get_flight ident=%q error=%v", ident, err)
		return errResult("calling AeroAPI failed: " + err.Error()), nil, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return errResult("reading AeroAPI's response failed: " + err.Error()), nil, nil
	}
	log.Printf("get_flight ident=%q status=%d dur=%s", ident, resp.StatusCode, time.Since(start).Round(time.Millisecond))

	text := strings.TrimSpace(string(body))
	if len(body) > maxBody {
		text = string(body[:maxBody]) + fmt.Sprintf("\n... [truncated at %d bytes; narrow start/end or lower max_pages]", maxBody)
	}
	if resp.StatusCode/100 != 2 {
		return errResult(fmt.Sprintf("AeroAPI returned HTTP %d: %s", resp.StatusCode, text)), nil, nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

func errResult(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg}}, IsError: true}
}

func newMCPServer(s *server) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "aeroapi", Title: "FlightAware AeroAPI", Version: "1.0.0"},
		&mcp.ServerOptions{Instructions: "Flight lookups through FlightAware AeroAPI. Use get_flight to find a flight's terminal, gate, times or status by flight number."})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_flight",
		Description: toolDesc,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: ptr(true)},
	}, s.getFlight)
	return srv
}

func ptr[T any](v T) *T { return &v }

type keyCtx struct{}

// handler serves /healthz, and /mcp with the caller's AeroAPI key taken from the path (/mcp/<key>) or a
// bearer header. Anything else is a 404. Each request gets its own MCP server bound to its key (the
// transport is stateless, so there's nothing to share between requests).
func handler(up *upstream) http.Handler {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return newMCPServer(&server{upstream: up, key: r.Context().Value(keyCtx{}).(string)})
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})

	withKey := func(w http.ResponseWriter, r *http.Request, key string) {
		r = r.WithContext(context.WithValue(r.Context(), keyCtx{}, key))
		r.URL.Path, r.URL.RawPath = "/mcp", ""
		mcpHandler.ServeHTTP(w, r)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
			w.Write([]byte("ok"))
			return
		case r.URL.Path == "/mcp":
			if key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && validKey(key) {
				withKey(w, r, key)
				return
			}
			http.Error(w, "unauthorized: put your AeroAPI key in the path (/mcp/<key>) or a bearer header", http.StatusUnauthorized)
			return
		}
		if key, ok := strings.CutPrefix(r.URL.Path, "/mcp/"); ok {
			if key = strings.TrimSuffix(key, "/"); validKey(key) {
				withKey(w, r, key)
				return
			}
		}
		http.NotFound(w, r)
	})
}

// validKey rejects what can't be an AeroAPI key, so stray paths stay 404s.
func validKey(k string) bool {
	if len(k) < 8 || len(k) > 256 {
		return false
	}
	for _, c := range k {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func main() {
	flag.Parse()

	baseURL := strings.TrimSuffix(os.Getenv("AEROAPI_BASE_URL"), "/")
	if baseURL == "" {
		baseURL = defaultBaseURL
	}

	up := &upstream{baseURL: baseURL, client: &http.Client{Timeout: 45 * time.Second}}
	log.Printf("aeroapi-mcp listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, handler(up)))
}
