package torznab

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
)

// Category is one Torznab/Newznab category.
type Category struct {
	ID            int        `json:"id"`
	Name          string     `json:"name"`
	SubCategories []Category `json:"subcategories,omitempty"`
}

// Capabilities describes an indexer's advertised capabilities.
type Capabilities struct {
	Search       bool
	BookSearch   bool
	TVSearch     bool
	Categories   []Category
	DefaultLimit int
	MaxLimit     int
	Protocol     string
}

type capsXML struct {
	XMLName xml.Name `xml:"caps"`
	Server  struct {
		Title   string `xml:"title,attr"`
		Version string `xml:"version,attr"`
	} `xml:"server"`
	Limits struct {
		Max     int `xml:"max,attr"`
		Default int `xml:"default,attr"`
	} `xml:"limits"`
	Searching struct {
		Search struct {
			Available       string `xml:"available,attr"`
			Supported       string `xml:"supported,attr"`
			SupportedParams string `xml:"supportedParams,attr"`
		} `xml:"search"`
		BookSearch struct {
			Available       string `xml:"available,attr"`
			Supported       string `xml:"supported,attr"`
			SupportedParams string `xml:"supportedParams,attr"`
		} `xml:"booksearch"`
		TVSearch struct {
			Available       string `xml:"available,attr"`
			Supported       string `xml:"supported,attr"`
			SupportedParams string `xml:"supportedParams,attr"`
		} `xml:"tvsearch"`
	} `xml:"searching"`
	Categories struct {
		Category []catXML `xml:"category"`
	} `xml:"categories"`
}

type catXML struct {
	ID      int      `xml:"id,attr"`
	Name    string   `xml:"name,attr"`
	SubCats []catXML `xml:"subcat"`
}

// capDoc is the parsed caps document (richer than Capabilities for test details).
type capDoc struct {
	Status        int
	ServerTitle   string
	ServerVersion string
	DefaultLimit  int
	MaxLimit      int
	Search        bool
	BookSearch    bool
	TVSearch      bool
	SearchParams  string
	Categories    []Category
}

func boolAttr(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	return v == "yes" || v == "true" || v == "1"
}

func categoryXMLToModel(c catXML) Category {
	out := Category{ID: c.ID, Name: c.Name}
	for _, s := range c.SubCats {
		out.SubCategories = append(out.SubCategories, Category{ID: s.ID, Name: s.Name})
	}
	return out
}

func parseCapsBytes(body []byte) (*capDoc, error) {
	txt := strings.TrimSpace(string(body))
	if txt == "" {
		return nil, errors.New("invalid caps XML: empty response")
	}
	if strings.HasPrefix(txt, "{") {
		return parseCapsJSON(body)
	}
	if isHTMLBody(txt) {
		return nil, errors.New("unexpected HTML response (indexer rejected key or is down)")
	}
	var x capsXML
	dec := xml.NewDecoder(strings.NewReader(txt))
	dec.CharsetReader = charsetReader
	if err := dec.Decode(&x); err != nil {
		return nil, fmt.Errorf("invalid caps XML: %v", err)
	}
	if x.XMLName.Local != "caps" {
		return nil, fmt.Errorf("invalid caps XML: root element <%s>", x.XMLName.Local)
	}
	doc := &capDoc{
		ServerTitle:   strings.TrimSpace(x.Server.Title),
		ServerVersion: strings.TrimSpace(x.Server.Version),
		DefaultLimit:  x.Limits.Default,
		MaxLimit:      x.Limits.Max,
		Search:        boolAttr(x.Searching.Search.Available) || boolAttr(x.Searching.Search.Supported),
		BookSearch:    boolAttr(x.Searching.BookSearch.Available) || boolAttr(x.Searching.BookSearch.Supported),
		TVSearch:      boolAttr(x.Searching.TVSearch.Available) || boolAttr(x.Searching.TVSearch.Supported),
		SearchParams:  strings.TrimSpace(x.Searching.Search.SupportedParams),
	}
	for _, c := range x.Categories.Category {
		doc.Categories = append(doc.Categories, categoryXMLToModel(c))
	}
	// Some servers advertise searching as available="true" but omit it entirely
	// when only search is supported; treat an explicit supported/available as truth.
	return doc, nil
}

func toInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%g", &f); err == nil {
			return int(f)
		}
	}
	return 0
}

func toStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if v == nil {
		return ""
	}
	return fmt.Sprintf("%v", v)
}

func parseCapsJSON(body []byte) (*capDoc, error) {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid caps XML: %v", err)
	}
	doc := &capDoc{}
	if srv, ok := m["server"].(map[string]any); ok {
		doc.ServerTitle = toStr(srv["title"])
		doc.ServerVersion = toStr(srv["version"])
	}
	if lim, ok := m["limits"].(map[string]any); ok {
		doc.DefaultLimit = toInt(lim["default"])
		doc.MaxLimit = toInt(lim["max"])
	}
	if sch, ok := m["searching"].(map[string]any); ok {
		flag := func(key string) bool {
			v, ok := sch[key]
			if !ok || v == nil {
				return false
			}
			switch t := v.(type) {
			case map[string]any:
				if a, ok := t["available"]; ok {
					if b, ok := a.(bool); ok {
						return b
					}
					return boolAttr(toStr(a))
				}
				if s, ok := t["supported"]; ok {
					if b, ok := s.(bool); ok {
						return b
					}
					return boolAttr(toStr(s))
				}
				return true
			case bool:
				return t
			case string:
				return boolAttr(t)
			}
			return false
		}
		doc.Search = flag("search")
		doc.BookSearch = flag("booksearch")
		doc.TVSearch = flag("tvsearch")
	}
	if cats, ok := m["categories"].([]any); ok {
		var walk func(items []any) []Category
		walk = func(items []any) []Category {
			var out []Category
			for _, it := range items {
				cm, ok := it.(map[string]any)
				if !ok {
					continue
				}
				c := Category{ID: toInt(cm["id"]), Name: toStr(cm["name"])}
				var subs []any
				if s, ok := cm["subCategories"].([]any); ok {
					subs = s
				} else if s, ok := cm["subcategories"].([]any); ok {
					subs = s
				}
				if len(subs) > 0 {
					c.SubCategories = walk(subs)
				}
				out = append(out, c)
			}
			return out
		}
		doc.Categories = walk(cats)
	}
	return doc, nil
}

func (d *capDoc) capabilities(protocol string) Capabilities {
	cats := d.Categories
	if cats == nil {
		cats = []Category{}
	}
	return Capabilities{
		Search:       d.Search,
		BookSearch:   d.BookSearch,
		TVSearch:     d.TVSearch,
		Categories:   cats,
		DefaultLimit: d.DefaultLimit,
		MaxLimit:     d.MaxLimit,
		Protocol:     protocol,
	}
}
