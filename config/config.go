// Package config loads typed configuration from defaults, JSON/YAML and environment variables.
package config

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

const maxFileBytes = 1024 * 1024

type Format string

const (
	FormatAuto Format = "" // .yaml/.yml select YAML; all other extensions retain JSON behavior
	FormatJSON Format = "json"
	FormatYAML Format = "yaml"
	// FormatDotEnv reads KEY=VALUE lines. Only keys matching a field's env tag
	// (with EnvPrefix) are used; other keys are ignored. Auto-detected for files
	// named ".env", ".env.*" or "*.env".
	FormatDotEnv Format = "dotenv"
)

type Options struct {
	Defaults     fs.FS // embedded defaults; DefaultsFile selects a file in it
	DefaultsFile string
	Files        []string // overlay files in order, before File
	File         string   // JSON/YAML/.env file; an explicitly supplied missing file is an error
	// OptionalFiles overlay after File in order; files that do not exist are skipped.
	OptionalFiles []string
	// FallbackFiles are candidates in priority order: only the first existing one is
	// loaded, e.g. {".env", "/etc/vouch/vouch.env"}. It applies after OptionalFiles.
	FallbackFiles []string
	// IgnoreBlankEnv treats environment variables and .env entries whose value is
	// empty or whitespace as unset, so `KEY=` placeholders keep the default.
	IgnoreBlankEnv bool
	Format         Format // default auto-detects from extension; explicit format overrides extension
	EnvPrefix      string
	LookupEnv      func(string) (string, bool) // nil uses os.LookupEnv
}

// Validator optionally checks cross-field constraints after loading.
type Validator interface{ Validate() error }

// Load loads a struct T in order: default tags, JSON/YAML file, then env tags.
// Nested value structs are supported. required:"true" rejects zero values.
// A load failure returns the zero T; no partially loaded configuration is exposed.
func Load[T any](opts Options) (T, error) {
	var result, zero T
	switch opts.Format {
	case FormatAuto, FormatJSON, FormatYAML, FormatDotEnv:
	default:
		return zero, errors.New("config: unsupported file format")
	}
	v := reflect.ValueOf(&result).Elem()
	if v.Kind() != reflect.Struct {
		return zero, errors.New("config: T must be a struct")
	}
	applyLayer := func(data []byte, path string) error {
		if len(data) > maxFileBytes {
			return errors.New("config: file exceeds 1 MiB")
		}
		if detectFormat(path, opts.Format) == FormatDotEnv {
			values, err := parseDotEnv(data)
			if err != nil {
				return err
			}
			return applyEnv(v, opts.EnvPrefix, mapLookup(values), opts.IgnoreBlankEnv)
		}
		return decodeFile(data, path, opts.Format, &result)
	}
	if err := walkInitializing(v, "", func(f reflect.StructField, value reflect.Value, path string) error {
		if s, ok := f.Tag.Lookup("default"); ok {
			if err := set(value, s); err != nil {
				return fmt.Errorf("config: invalid default for %s (%s)", path, value.Type())
			}
		}
		return nil
	}); err != nil {
		return zero, err
	}
	if opts.DefaultsFile != "" {
		if opts.Defaults == nil {
			return zero, errors.New("config: Defaults FS required")
		}
		f, err := opts.Defaults.Open(opts.DefaultsFile)
		if err != nil {
			return zero, err
		}
		data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
		f.Close()
		if err != nil {
			return zero, err
		}
		if err = applyLayer(data, opts.DefaultsFile); err != nil {
			return zero, err
		}
	}
	loadLayer := func(path string, optional bool) (bool, error) {
		data, err := readFile(path)
		if err != nil {
			if optional && errors.Is(err, fs.ErrNotExist) {
				return false, nil
			}
			return false, err
		}
		return true, applyLayer(data, path)
	}
	for _, path := range opts.Files {
		if _, err := loadLayer(path, false); err != nil {
			return zero, err
		}
	}
	if opts.File != "" {
		if _, err := loadLayer(opts.File, false); err != nil {
			return zero, err
		}
	}
	for _, path := range opts.OptionalFiles {
		if _, err := loadLayer(path, true); err != nil {
			return zero, err
		}
	}
	for _, path := range opts.FallbackFiles {
		found, err := loadLayer(path, true)
		if err != nil {
			return zero, err
		}
		if found {
			break
		}
	}
	lookup := opts.LookupEnv
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if err := applyEnv(v, opts.EnvPrefix, lookup, opts.IgnoreBlankEnv); err != nil {
		return zero, err
	}
	if err := walk(v, "", func(f reflect.StructField, value reflect.Value, path string) error {
		required := f.Tag.Get("required")
		if required != "" && required != "true" && required != "false" {
			return fmt.Errorf("config: invalid required tag on %s", path)
		}
		if required == "true" && value.IsZero() {
			return fmt.Errorf("config: %s is required", path)
		}
		return validateRules(f, value, path)
	}); err != nil {
		return zero, err
	}
	if err := validateNested(v, 0); err != nil {
		return zero, err
	}
	if validator, ok := any(&result).(Validator); ok {
		if err := validator.Validate(); err != nil {
			return zero, fmt.Errorf("config: validation failed: %w", err)
		}
	}
	return result, nil
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("config: open file: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("config: read file: %w", err)
	}
	return data, nil
}

func detectFormat(path string, format Format) Format {
	if format != FormatAuto {
		return format
	}
	base := strings.ToLower(filepath.Base(path))
	switch {
	case base == ".env", strings.HasPrefix(base, ".env."), strings.HasSuffix(base, ".env"):
		return FormatDotEnv
	}
	switch filepath.Ext(base) {
	case ".yaml", ".yml":
		return FormatYAML
	}
	return FormatJSON
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// applyEnv sets every field with an env tag found by lookup.
func applyEnv(v reflect.Value, prefix string, lookup func(string) (string, bool), ignoreBlank bool) error {
	return walkInitializing(v, "", func(f reflect.StructField, value reflect.Value, path string) error {
		name := f.Tag.Get("env")
		if name == "" || name == "-" {
			return nil
		}
		key := prefix + name
		s, ok := lookup(key)
		if !ok || ignoreBlank && strings.TrimSpace(s) == "" {
			return nil
		}
		if err := set(value, s); err != nil {
			return fmt.Errorf("config: invalid environment variable %s for %s (%s)", key, path, value.Type())
		}
		return nil
	})
}

func decodeFile(data []byte, path string, format Format, target any) error {
	if len(data) > maxFileBytes {
		return errors.New("config: file exceeds 1 MiB")
	}
	format = detectFormat(path, format)
	if format == FormatDotEnv {
		return errors.New("config: .env content cannot be decoded as a document")
	}
	if format == FormatYAML {
		return decodeYAML(data, target)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
		return errors.New("config: file must contain a JSON object")
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return errors.New("config: invalid JSON configuration or unknown field")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("config: file must contain exactly one JSON object")
	}
	return nil
}

var textType = reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()
var durationType = reflect.TypeOf(time.Duration(0))

func walk(v reflect.Value, prefix string, fn func(reflect.StructField, reflect.Value, string) error) error {
	return walkFields(v, prefix, fn, false, map[reflect.Type]bool{}, 0)
}
func walkInitializing(v reflect.Value, prefix string, fn func(reflect.StructField, reflect.Value, string) error) error {
	return walkFields(v, prefix, fn, true, map[reflect.Type]bool{}, 0)
}
func walkFields(v reflect.Value, prefix string, fn func(reflect.StructField, reflect.Value, string) error, initialize bool, ancestors map[reflect.Type]bool, depth int) error {
	if depth > 64 {
		return errors.New("config: nesting exceeds limit")
	}
	ancestors[v.Type()] = true
	defer delete(ancestors, v.Type())
	for i := 0; i < v.NumField(); i++ {
		f, value := v.Type().Field(i), v.Field(i)
		if !f.IsExported() {
			continue
		}
		path := prefix + f.Name
		if err := fn(f, value, path); err != nil {
			return err
		}
		child := value
		var pending bool
		if value.Kind() == reflect.Pointer {
			if value.Type().Elem().Kind() != reflect.Struct || value.Type().Implements(textType) {
				continue
			}
			if value.IsNil() {
				if !initialize || ancestors[value.Type().Elem()] {
					continue
				}
				child = reflect.New(value.Type().Elem()).Elem()
				pending = true
			} else {
				child = value.Elem()
			}
		}
		if child.Kind() == reflect.Struct && !child.Addr().Type().Implements(textType) {
			if err := walkFields(child, path+".", fn, initialize, ancestors, depth+1); err != nil {
				return err
			}
			if pending && !child.IsZero() {
				value.Set(child.Addr())
			}
		}
	}
	return nil
}

func set(v reflect.Value, s string) error {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return set(v.Elem(), s)
	}
	if v.Addr().Type().Implements(textType) {
		return v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
	}
	if v.Type() == durationType {
		d, err := time.ParseDuration(s)
		if err == nil {
			v.SetInt(int64(d))
		}
		return err
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(s)
	case reflect.Bool:
		x, err := strconv.ParseBool(s)
		if err != nil {
			return err
		}
		v.SetBool(x)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		x, err := strconv.ParseInt(s, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetInt(x)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		x, err := strconv.ParseUint(s, 10, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetUint(x)
	case reflect.Float32, reflect.Float64:
		x, err := strconv.ParseFloat(s, v.Type().Bits())
		if err != nil {
			return err
		}
		v.SetFloat(x)
	case reflect.Slice:
		if v.Type().Elem().Kind() != reflect.String {
			// JSON arrays keep working; otherwise comma-separated encoding.TextUnmarshaler
			// elements (e.g. []netip.Prefix).
			if strings.HasPrefix(strings.TrimSpace(s), "[") || !listElement(v.Type().Elem()) {
				return json.Unmarshal([]byte(s), v.Addr().Interface())
			}
			parts := []string{}
			if strings.TrimSpace(s) != "" {
				parts = strings.Split(s, ",")
			}
			out := reflect.MakeSlice(v.Type(), len(parts), len(parts))
			for i, part := range parts {
				if err := set(out.Index(i), strings.TrimSpace(part)); err != nil {
					return fmt.Errorf("invalid list element %d", i)
				}
			}
			v.Set(out)
			return nil
		}
		parts := []string{}
		if s != "" {
			parts = strings.Split(s, ",")
		}
		out := reflect.MakeSlice(v.Type(), len(parts), len(parts))
		for i, part := range parts {
			out.Index(i).SetString(strings.TrimSpace(part))
		}
		v.Set(out)
	default:
		return errors.New("unsupported field type")
	}
	return nil
}

// listElement reports whether elements are encoding.TextUnmarshaler values.
// Other non-string slices keep their JSON-array-only form for compatibility.
func listElement(t reflect.Type) bool { return reflect.PointerTo(t).Implements(textType) }
