package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/actindo/actindo-cli/internal/api"
	"github.com/actindo/actindo-cli/internal/errs"
	"github.com/actindo/actindo-cli/internal/output"
	"github.com/actindo/actindo-cli/internal/spec"
)

// pageSize is the limit --all requests per page.
const pageSize = 100

// readData reads --data: inline content, @file, or - / @- for stdin.
func readData(v string, a *App) ([]byte, error) {
	switch {
	case v == "":
		return nil, nil
	case v == "-" || v == "@-":
		b, err := io.ReadAll(a.Stdin)
		if err != nil {
			return nil, err
		}
		return b, nil
	case strings.HasPrefix(v, "@"):
		b, err := os.ReadFile(v[1:])
		if err != nil {
			return nil, errs.Usage("read --data file: %v", err)
		}
		return b, nil
	default:
		return []byte(v), nil
	}
}

// send performs one request and prints the response.
func (a *App) send(ctx context.Context, client *api.Client, req *api.Request) error {
	p, err := a.printer()
	if err != nil {
		return err
	}
	resp, err := client.Do(ctx, req)
	if err != nil {
		return err
	}
	return p.Print(resp.Header.Get("Content-Type"), resp.Body)
}

// paginate fetches every page of a list or search and prints NDJSON. GET
// lists page with limit/offset query parameters, searches with limit/offset
// in the body; cursor-paged endpoints follow pagination.nextCursor.
func (a *App) paginate(ctx context.Context, client *api.Client, req *api.Request, op *spec.Operation) error {
	p, err := a.printer()
	if err != nil {
		return err
	}
	inBody := op.Method == "query"
	var body map[string]any
	if inBody {
		if err := json.Unmarshal(req.Body, &body); err != nil || body == nil {
			return errs.Usage("--all needs a JSON object body")
		}
	}
	offset := 0
	if inBody {
		if n, ok := body["offset"].(float64); ok {
			offset = int(n)
		}
	} else if v := req.Query.Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return errs.Usage("invalid --offset %q", v)
		}
		offset = n
	}
	cursor := ""
	for {
		if inBody {
			body["limit"] = pageSize
			if cursor != "" {
				body["cursor"] = cursor
				delete(body, "offset")
			} else {
				body["offset"] = offset
			}
			b, _ := json.Marshal(body)
			req.Body = b
		} else {
			req.Query.Set("limit", strconv.Itoa(pageSize))
			if cursor != "" {
				req.Query.Set("cursor", cursor)
				req.Query.Del("offset")
			} else {
				req.Query.Set("offset", strconv.Itoa(offset))
			}
		}
		resp, err := client.Do(ctx, req)
		if err != nil {
			return err
		}
		var page struct {
			Data       []json.RawMessage `json:"data"`
			Pagination struct {
				HasMore    bool   `json:"hasMore"`
				NextCursor string `json:"nextCursor"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(resp.Body, &page); err != nil {
			return errs.New(errs.ExitGeneral, "CLI.UNEXPECTED_RESPONSE", "--all expects a list response: %v", err)
		}
		for _, raw := range page.Data {
			item, err := output.Decode(raw)
			if err != nil {
				return err
			}
			if err := p.Item(item); err != nil {
				return err
			}
		}
		if !page.Pagination.HasMore || len(page.Data) == 0 {
			return nil
		}
		if page.Pagination.NextCursor != "" {
			cursor = page.Pagination.NextCursor
		} else {
			offset += len(page.Data)
		}
	}
}

// printDryRun prints the request that would be sent.
func (a *App) printDryRun(req *api.Request) error {
	_, p, _, err := a.profile()
	if err != nil {
		return err
	}
	origin := "https://<host>"
	if p != nil && p.Host != "" {
		origin = p.Host
	}
	c := &api.Client{Origin: origin}
	out := map[string]any{"method": req.Method, "url": c.URL(req)}
	if len(req.Header) > 0 {
		h := map[string]string{}
		for k := range req.Header {
			h[k] = req.Header.Get(k)
		}
		out["headers"] = h
	}
	if req.Body != nil {
		if output.IsJSON(req.ContentType) && json.Valid(req.Body) {
			out["body"] = json.RawMessage(req.Body)
		} else {
			out["body"] = string(req.Body)
		}
		out["contentType"] = req.ContentType
	}
	b, _ := json.Marshal(out)
	pr, err := a.printer()
	if err != nil {
		return err
	}
	return pr.Print("application/json", b)
}
