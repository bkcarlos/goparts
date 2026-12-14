package httpx

import (
	"fmt"
	"net/http"
	"strconv"
)

// PageConfig configures ParsePage. Zero values select the defaults shown.
type PageConfig struct {
	PageParam   string // default "page" (1-based)
	SizeParam   string // default "page_size"
	DefaultSize int    // default 20
	MaxSize     int    // default 100; larger requests are rejected, not clamped
}

// Page is a parsed page request.
type Page struct {
	Number int // 1-based
	Size   int
	Offset int // (Number-1)*Size, ready for SQL OFFSET
	Limit  int // == Size
}

// ParsePage reads page and page size from the query string. Missing values use
// the defaults; malformed, non-positive or oversize values are 400
// *RequestError. Oversize sizes are rejected rather than silently clamped so
// clients notice.
func ParsePage(r *http.Request, cfg PageConfig) (Page, error) {
	if cfg.PageParam == "" {
		cfg.PageParam = "page"
	}
	if cfg.SizeParam == "" {
		cfg.SizeParam = "page_size"
	}
	if cfg.DefaultSize <= 0 {
		cfg.DefaultSize = 20
	}
	if cfg.MaxSize <= 0 {
		cfg.MaxSize = 100
	}
	if cfg.DefaultSize > cfg.MaxSize {
		cfg.DefaultSize = cfg.MaxSize
	}
	q := r.URL.Query()
	number, err := positive(q.Get(cfg.PageParam), 1, cfg.PageParam, 0)
	if err != nil {
		return Page{}, err
	}
	size, err := positive(q.Get(cfg.SizeParam), cfg.DefaultSize, cfg.SizeParam, cfg.MaxSize)
	if err != nil {
		return Page{}, err
	}
	const maxOffset = 1 << 31
	if int64(number-1)*int64(size) > maxOffset {
		return Page{}, &RequestError{Status: http.StatusBadRequest, Code: "invalid_parameter", Message: fmt.Sprintf("parameter %q is too large", cfg.PageParam)}
	}
	return Page{Number: number, Size: size, Offset: (number - 1) * size, Limit: size}, nil
}

func positive(raw string, def int, name string, max int) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, &RequestError{Status: http.StatusBadRequest, Code: "invalid_parameter", Message: fmt.Sprintf("parameter %q must be a positive integer", name), Err: err}
	}
	if max > 0 && n > max {
		return 0, &RequestError{Status: http.StatusBadRequest, Code: "invalid_parameter", Message: fmt.Sprintf("parameter %q must be at most %d", name, max)}
	}
	return n, nil
}
