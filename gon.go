package hypergon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"codeberg.org/dadanrm/hypergon/logging"
)

// Custom http error type
type HypergonError interface {
	Error() string
	StatusCode() int
	ContentType() string
}

type httperror struct {
	status  int
	message string
}

func (he *httperror) ContentType() string {
	return "text/plain; charset=utf-8"
}

func (he httperror) StatusCode() int {
	return he.status
}

func (he httperror) Error() string {
	return fmt.Sprintf("Status: %d, Message: %s", he.status, he.message)
}

func HttpError(status int, message string) HypergonError {
	return &httperror{status: status, message: message}
}

type jsonerror struct {
	Status int            `json:"status"`
	Data   map[string]any `json:"data"`
}

func (he *jsonerror) ContentType() string {
	return "application/json"
}

func (he *jsonerror) StatusCode() int {
	return he.Status
}

func (he *jsonerror) Error() string {
	jsonData, err := json.Marshal(he)
	if err != nil {
		return fmt.Sprintf(`{"code":500, "message":"failed to marshal error: %v"}`, err)
	}

	return string(jsonData)
}

func JSONError(status int, data map[string]any) HypergonError {
	return &jsonerror{Status: status, Data: data}
}

// HandlerFunc is a custom http handler that can return an error
type HandlerFunc func(http.ResponseWriter, *http.Request) HypergonError

func (h HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h(w, r); err != nil {
		w.Header().Set("Content-Type", err.ContentType())

		w.WriteHeader(err.StatusCode())

		w.Write([]byte(err.Error()))
	}
}

// Middleware func type for easy middleware typing.
type Middleware func(HandlerFunc) HandlerFunc

// Hyper act as a custom web router multiplexer that utilizes the standard library.
type Hyper struct {
	mux         *http.ServeMux
	server      *http.Server
	middlewares []Middleware
	mu          sync.Mutex
}

func New() *Hyper {
	return &Hyper{
		mux:         http.NewServeMux(),
		middlewares: []Middleware{},
	}
}

// Use method will accept a middleware.
func (hy *Hyper) Use(m Middleware) {
	hy.middlewares = append([]Middleware{m}, hy.middlewares...) // ensures first added runs first.
}

func (hy *Hyper) Chain(middlewares ...Middleware) {
	for _, mw := range middlewares {
		hy.Use(mw)
	}
}

// The implemetation of custom http handler
func (hy *Hyper) Action(pattern string, handler HandlerFunc) {
	finalHandler := handler

	for _, m := range hy.middlewares {
		finalHandler = m(finalHandler)
	}

	hy.mux.Handle(pattern, finalHandler)
}

func (hy *Hyper) Group(prefix string) *Hyper {

	cleanPrefix := "/" + strings.Trim(prefix, "/")

	group := &Hyper{
		mux:         http.NewServeMux(),
		middlewares: make([]Middleware, len(hy.middlewares)),
	}

	copy(group.middlewares, hy.middlewares)

	pattern := cleanPrefix + "/"

	hy.mux.Handle(pattern, http.StripPrefix(prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		group.mux.ServeHTTP(w, r)
	})))

	return group
}

// Start the server
//
// Accepts adn address eg. `:8000`
func (hy *Hyper) Start(address string) error {
	hy.mu.Lock()
	hy.server = &http.Server{
		Addr:    address,
		Handler: logging.Logging(hy.mux),
	}
	hy.mu.Unlock()

	return hy.server.ListenAndServe()
}

func (hy *Hyper) Shutdown(ctx context.Context) error {
	hy.mu.Lock()
	server := hy.server
	hy.mu.Unlock()

	if server == nil {
		return errors.New("server not running")
	}

	return hy.server.Shutdown(ctx)
}

// Adapter for handling native implementation of standard handlers for Hyper.
func AdapterHandler(h http.Handler) HandlerFunc {
	// return func(w http.ResponseWriter, r *http.Request) error {
	// 	h.ServeHTTP(w, r)
	// 	return nil
	// }
	return func(w http.ResponseWriter, r *http.Request) HypergonError {
		h.ServeHTTP(w, r)
		return nil
	}
}

// This will convert the Hyper HandlerFunc to native handler.
func Adapter(h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
}
