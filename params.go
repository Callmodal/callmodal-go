package callmodal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"time"
)

// encodeParams reads a *XxxParams struct: fields tagged `query:"name"` become query parameters and fields tagged
// `header:"name"` become headers. Nil pointers, nil slices and nil maps are left out; slices repeat the key; maps
// and other objects are sent as JSON; time.Time is RFC 3339.
func encodeParams(params any) (url.Values, http.Header, error) {
	query := url.Values{}
	header := http.Header{}
	if params == nil {
		return query, header, nil
	}
	v := reflect.ValueOf(params)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return query, header, nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return nil, nil, fmt.Errorf("callmodal: parameters must be a struct, got %s", v.Kind())
	}
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, inQuery := f.Tag.Lookup("query")
		if !inQuery {
			var inHeader bool
			name, inHeader = f.Tag.Lookup("header")
			if !inHeader {
				continue
			}
		}
		values, err := paramValues(v.Field(i))
		if err != nil {
			return nil, nil, fmt.Errorf("callmodal: parameter %q: %w", name, err)
		}
		for _, value := range values {
			if inQuery {
				query.Add(name, value)
			} else {
				header.Add(name, value)
			}
		}
	}
	return query, header, nil
}

func paramValues(v reflect.Value) ([]string, error) {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
	}
	if t, ok := v.Interface().(time.Time); ok {
		return []string{t.Format(time.RFC3339Nano)}, nil
	}
	switch v.Kind() {
	case reflect.String:
		return []string{v.String()}, nil
	case reflect.Bool:
		return []string{strconv.FormatBool(v.Bool())}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return []string{strconv.FormatInt(v.Int(), 10)}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return []string{strconv.FormatUint(v.Uint(), 10)}, nil
	case reflect.Float32, reflect.Float64:
		return []string{strconv.FormatFloat(v.Float(), 'f', -1, 64)}, nil
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return nil, nil
		}
		var out []string
		for i := 0; i < v.Len(); i++ {
			item, err := paramValues(v.Index(i))
			if err != nil {
				return nil, err
			}
			out = append(out, item...)
		}
		return out, nil
	case reflect.Map:
		if v.IsNil() {
			return nil, nil
		}
		fallthrough
	default:
		b, err := json.Marshal(v.Interface())
		if err != nil {
			return nil, err
		}
		return []string{string(b)}, nil
	}
}
