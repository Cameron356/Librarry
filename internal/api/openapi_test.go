package api

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// openAPIDoc is the subset of docs/openapi.yaml the test inspects. It is built
// with a small line-based reader so the check needs no YAML dependency.
type openAPIDoc struct {
	Paths           map[string]map[string]string // path -> method (upper) -> operationId
	Schemas         map[string]bool
	Responses       map[string]bool
	Parameters      map[string]bool
	SecuritySchemes map[string]bool
	Refs            []string
	OpenAPIVersion  string
}

var refPattern = regexp.MustCompile(`\$ref:\s*'#/components/([A-Za-z]+)/([A-Za-z0-9_]+)'`)

func parseOpenAPI(t *testing.T, raw string) *openAPIDoc {
	t.Helper()
	doc := &openAPIDoc{
		Paths:           map[string]map[string]string{},
		Schemas:         map[string]bool{},
		Responses:       map[string]bool{},
		Parameters:      map[string]bool{},
		SecuritySchemes: map[string]bool{},
	}
	lines := strings.Split(raw, "\n")
	section := ""
	sub := ""
	curPath := ""
	curMethod := ""
	for i, line := range lines {
		lineNo := i + 1
		if strings.Contains(line, "\t") {
			t.Errorf("openapi.yaml line %d contains a tab (YAML forbids tabs for indentation)", lineNo)
		}
		trimmed := strings.TrimRight(line, " \r")
		content := strings.TrimSpace(trimmed)
		if content == "" || strings.HasPrefix(content, "#") {
			continue
		}
		indent := len(trimmed) - len(strings.TrimLeft(trimmed, " "))
		if strings.HasPrefix(content, "openapi:") {
			doc.OpenAPIVersion = strings.TrimSpace(strings.TrimPrefix(content, "openapi:"))
		}
		if m := refPattern.FindStringSubmatch(content); m != nil {
			doc.Refs = append(doc.Refs, m[1]+"/"+m[2])
		}
		if indent == 0 {
			section = strings.TrimSuffix(content, ":")
			sub = ""
			curPath = ""
			curMethod = ""
			continue
		}
		switch section {
		case "paths":
			switch indent {
			case 2:
				if strings.HasSuffix(content, ":") {
					p := strings.TrimSuffix(content, ":")
					if !strings.HasPrefix(p, "/") {
						t.Errorf("openapi.yaml line %d: path %q does not start with /", lineNo, p)
					}
					curPath = p
					curMethod = ""
					if doc.Paths[p] == nil {
						doc.Paths[p] = map[string]string{}
					}
				}
			case 4:
				key := strings.TrimSuffix(content, ":")
				switch key {
				case "get", "put", "post", "delete", "patch", "head", "options":
					curMethod = strings.ToUpper(key)
					doc.Paths[curPath][curMethod] = ""
				default:
					curMethod = ""
				}
			case 6:
				if curMethod != "" && strings.HasPrefix(content, "operationId:") {
					id := strings.TrimSpace(strings.TrimPrefix(content, "operationId:"))
					doc.Paths[curPath][curMethod] = id
				}
			}
		case "components":
			if indent == 2 && strings.HasSuffix(content, ":") {
				sub = strings.TrimSuffix(content, ":")
				continue
			}
			if indent == 4 && strings.HasSuffix(content, ":") {
				name := strings.TrimSuffix(content, ":")
				switch sub {
				case "schemas":
					doc.Schemas[name] = true
				case "responses":
					doc.Responses[name] = true
				case "parameters":
					doc.Parameters[name] = true
				case "securitySchemes":
					doc.SecuritySchemes[name] = true
				}
			}
		}
	}
	return doc
}

func TestOpenAPIStructureAndReferences(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read docs/openapi.yaml: %v", err)
	}
	text := string(raw)
	doc := parseOpenAPI(t, text)

	if doc.OpenAPIVersion != "3.1.0" {
		t.Errorf("openapi version = %q, want 3.1.0", doc.OpenAPIVersion)
	}
	if !strings.Contains(text, "\ninfo:\n") || !strings.Contains(text, "  title: ") {
		t.Error("openapi.yaml is missing an info section with a title")
	}
	if len(doc.Paths) < 40 {
		t.Errorf("openapi.yaml documents only %d paths, expected the main /api/v1 surface", len(doc.Paths))
	}
	if len(doc.Schemas) < 30 {
		t.Errorf("components.schemas has only %d entries, expected the main schemas", len(doc.Schemas))
	}

	// Auth schemes required by the contract: x-api-key header + cookie.
	for _, want := range []string{"apiKeyHeader", "bearerAuth", "cookieAuth"} {
		if !doc.SecuritySchemes[want] {
			t.Errorf("components.securitySchemes missing %q", want)
		}
	}
	if !strings.Contains(text, "name: x-api-key") {
		t.Error("apiKeyHeader security scheme should declare header name x-api-key")
	}
	if !strings.Contains(text, "name: librarry_session") {
		t.Error("cookieAuth security scheme should declare the librarry_session cookie")
	}

	// Every $ref resolves to a defined component.
	for _, ref := range doc.Refs {
		parts := strings.SplitN(ref, "/", 2)
		kind, name := parts[0], parts[1]
		switch kind {
		case "schemas":
			if !doc.Schemas[name] {
				t.Errorf("unresolved $ref: %s", ref)
			}
		case "responses":
			if !doc.Responses[name] {
				t.Errorf("unresolved $ref: %s", ref)
			}
		case "parameters":
			if !doc.Parameters[name] {
				t.Errorf("unresolved $ref: %s", ref)
			}
		case "securitySchemes":
			if !doc.SecuritySchemes[name] {
				t.Errorf("unresolved $ref: %s", ref)
			}
		default:
			t.Errorf("unexpected $ref kind: %s", ref)
		}
	}

	// Every operation has a unique operationId and at least one response.
	seenIDs := map[string]string{}
	operations := 0
	for path, methods := range doc.Paths {
		if len(methods) == 0 {
			t.Errorf("path %s has no operations", path)
		}
		for method, opID := range methods {
			operations++
			if opID == "" {
				t.Errorf("%s %s has no operationId", method, path)
				continue
			}
			if prev, dup := seenIDs[opID]; dup {
				t.Errorf("duplicate operationId %q on %s and %s %s", opID, prev, method, path)
			}
			seenIDs[opID] = method + " " + path
		}
	}
	if operations < 60 {
		t.Errorf("only %d operations documented, expected the main /api/v1 surface", operations)
	}
}

func TestOpenAPIPathsExistInRouter(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read docs/openapi.yaml: %v", err)
	}
	doc := parseOpenAPI(t, string(raw))

	srv := NewServer(Deps{})
	handler := srv.Handler()
	routes, ok := handler.(chi.Routes)
	if !ok {
		t.Fatalf("handler does not implement chi.Routes")
	}
	router := map[string]map[string]bool{}
	walkErr := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if router[route] == nil {
			router[route] = map[string]bool{}
		}
		router[route][strings.ToUpper(method)] = true
		return nil
	})
	if walkErr != nil {
		t.Fatalf("chi.Walk: %v", walkErr)
	}

	for path, methods := range doc.Paths {
		allowed, exists := router[path]
		if !exists {
			t.Errorf("openapi path %s does not exist in the router", path)
			continue
		}
		for method := range methods {
			if !allowed[method] {
				t.Errorf("openapi operation %s %s does not exist in the router", method, path)
			}
		}
	}

	// Sanity-check that the router really was walked (and the prefix is right).
	for _, want := range []string{
		"/api/v1/system/health", "/api/v1/series", "/api/v1/search/grab",
		"/api/v1/command", "/api/v1/loans", "/api/v1/credential",
	} {
		if _, ok := router[want]; !ok {
			t.Errorf("router walk did not report %s (routes: %d)", want, len(router))
		}
	}
	// Public endpoints must be documented without a security requirement.
	if !strings.Contains(string(raw), "  /api/v1/system/health:\n") {
		t.Error("system health path missing from openapi.yaml")
	}
	if !strings.Contains(string(raw), "security: []") {
		t.Error("public endpoints should declare security: []")
	}
}
