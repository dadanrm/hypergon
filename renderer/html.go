package renderer

import (
	"bytes"
	"encoding/json"
	"html"
	"html/template"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"codeberg.org/dadanrm/hypergon"
)

type RendererHook func(http.ResponseWriter, *http.Request, map[string]any)

type HTMLRenderConfig struct {
	// Layout name declaration.
	// Default: "layout.html"
	Layout string
	// TemplateDirs where you declare where are your html templates are in.
	//
	// Default:  []string{"templates", "templates/partials"}
	TemplateDirs []string

	// Add custom functionality within your html template
	CustomFuncs map[string]any
}

// HTMLRender accepts templates and a layout that will parse all necessary html files.
type HTMLRender struct {
	templates *template.Template
	layout    string
	hooks     []RendererHook
}

// The constructor for the HTMLRender.
func NewHTMLRenderer(cfg ...HTMLRenderConfig) *HTMLRender {
	config := HTMLRenderConfig{
		Layout:       "layout.html",
		TemplateDirs: []string{"templates"},
	}

	if len(cfg) > 0 {
		config = cfg[0]
	}

	funcs := template.FuncMap{
		"formatDate": formatDate,
		// This temlate functions handles pointers in templates.
		"deref": func(value any) any {
			if value == nil {
				return ""
			}

			switch v := value.(type) {
			case *string:
				if v == nil {
					return ""
				}
				return *v
			case *int:
				if v == nil {
					return 0
				}
				return *v
			case *bool:
				if v == nil {
					return false
				}
				return *v
			default:
				return value
			}
		},
		"unescape": html.UnescapeString, // WARN: use this with caution
	}

	maps.Copy(funcs, config.CustomFuncs)

	// Start with an empty template set
	tmpls := template.New("").Funcs(funcs)

	// Recursively parse all .html files in each provided template directory
	for _, tmplDir := range config.TemplateDirs {
		// Ensure tmplDir is clean for path subtraction later
		baseDir := filepath.Clean(tmplDir)

		err := filepath.Walk(baseDir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}

			if !info.IsDir() && filepath.Ext(path) == ".html" {
				// 1. Calculate the relative path (e.g., "auth/login.html")
				relPath, err := filepath.Rel(baseDir, path)
				if err != nil {
					return err
				}

				// 2. Read the file content
				b, err := os.ReadFile(path)
				if err != nil {
					return err
				}

				// 3. Associate the content with the relative path name
				// Use filepath.ToSlash to ensure consistency across Windows/Linux
				name := filepath.ToSlash(relPath)
				_, err = tmpls.New(name).Parse(string(b))
				if err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			log.Fatalf("Failed to parse templates in %s: %v", tmplDir, err)
		}
	}

	// WARN: Print parsed templates to ensure they are loaded
	//	log.Println("Templates parsed:", tmpls.DefinedTemplates())

	return &HTMLRender{
		templates: tmpls,
		layout:    config.Layout,
		hooks:     []RendererHook{},
	}
}

// Allows adding a hook to modify data globally.
func (r *HTMLRender) AddHook(hook RendererHook) {
	r.hooks = append([]RendererHook{hook}, r.hooks...)
}

// Render renders a html page with layout.
// The name must unique so it wont be a conflict to other html pages.
func (r *HTMLRender) Render(w http.ResponseWriter, req *http.Request, name string, data map[string]any) hypergon.HypergonError {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	if data == nil {
		data = make(map[string]any)
	}

	for _, hook := range r.hooks {
		hook(w, req, data)
	}

	// Render the content template to a buffer
	var contentBuffer bytes.Buffer
	err := r.templates.ExecuteTemplate(&contentBuffer, name, data)
	if err != nil {
		return hypergon.HttpError(http.StatusInternalServerError, "Content render error: "+err.Error())
	}

	safeContent := sanitizeHTML(contentBuffer.String())

	err = r.templates.ExecuteTemplate(w, r.layout, map[string]any{
		"Content": template.HTML(safeContent),
		"Data":    data,
	})
	if err != nil {
		return hypergon.HttpError(http.StatusInternalServerError, "Content render error: "+err.Error())
	}

	return nil
}

// RenderPartial renders a partial template without the layout
// The name must unique so it wont be a conflict to other partial htmls.
func (r *HTMLRender) RenderPartial(w http.ResponseWriter, name string, data any) hypergon.HypergonError {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// Render just the partial template directly to the response
	if err := r.templates.ExecuteTemplate(w, name, data); err != nil {
		return hypergon.HttpError(http.StatusInternalServerError, "Content render error:"+err.Error())
	}
	return nil
}

// RenderClientComponent handles SSR rendered javascript component (e.g. React, Vue, Svelte)
//
// This sets headers Hyper-Component as the trigger to perform encoding `PageData` to the response and will handle by the javascript to hydrate
func (r *HTMLRender) RenderClientComponent(w http.ResponseWriter, rq *http.Request, component string, props map[string]any) hypergon.HypergonError {
	page := map[string]any{
		"component": component,
		"props":     props,
		"url":       rq.URL.Path,
		"version":   "1.0",
	}

	// This will return only the jsonify props to handle client side fetches
	if rq.Header.Get("Hyper-Component") == "true" && rq.Header.Get("Hyper-Component-Props") == "true" {
		if err := json.NewEncoder(w).Encode(props); err != nil {
			return hypergon.HttpError(http.StatusInternalServerError, "JSON encoding error: "+err.Error())
		}
		return nil
	}

	if rq.Header.Get("Hyper-Component") == "true" {
		return setInertiaWithEncodedJsonPageData(w, rq, page)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	pageJSON, _ := json.Marshal(page)
	data := map[string]any{
		"PageData": template.HTML(pageJSON),
	}

	if err := r.templates.ExecuteTemplate(w, r.layout, data); err != nil {
		return hypergon.HttpError(http.StatusInternalServerError, "Root render error: "+err.Error())
	}
	return nil
}

// RenderClientComponent handles redirection from SSR -> CSR javascript component.
func (r *HTMLRender) ClientComponentRedirect(w http.ResponseWriter, rq *http.Request, url string) hypergon.HypergonError {
	if rq.Header.Get("Hyper-Component") == "true" {
		w.Header().Set("Hyper-Component-Location", url)
		w.WriteHeader(http.StatusConflict)
		return nil

	}

	http.Redirect(w, rq, url, http.StatusNotFound)
	return nil
}

func setInertiaWithEncodedJsonPageData(w http.ResponseWriter, _ *http.Request, page any) hypergon.HypergonError {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Hyper-Component", "true") // Required response header
	w.Header().Set("Vary", "Hyper-Component") // Helps browsers cache correctly

	if err := json.NewEncoder(w).Encode(page); err != nil {
		return hypergon.HttpError(http.StatusInternalServerError, "JSON encoding error: "+err.Error())
	}
	return nil

}

func sanitizeHTML(input string) string {
	// Regex to match all <script> tags (both inline and external)
	re := regexp.MustCompile(`(?i)<script[^>]*>.*?</script>`)

	// Replace matches using a custom function
	safe := re.ReplaceAllStringFunc(input, func(tag string) string {
		// Check if the <script> tag contains 'src=' (indicating an external script)
		if strings.Contains(strings.ToLower(tag), " src=") {
			return tag // Keep external script tags
		}
		return "" // Remove inline scripts
	})

	// Escape remaining dangerous characters
	return safe
}

func formatDate(date *time.Time, layout string) string {
	if date == nil {
		return "Invalid Date"
	}

	return date.Format(layout)
}
