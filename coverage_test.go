package callmodal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The API document lives at the repository root; the test is skipped when the module is used outside the
// repository (for example from the module cache).
func loadOpenAPI(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "openapi", "openapi.json"))
	if os.IsNotExist(err) {
		t.Skip("openapi/openapi.json is not reachable from this checkout")
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// TestOperationCoverage asserts both directions: every operationId of `paths` has a method, and every method
// in the index names an operation of the document and exists on the client.
func TestOperationCoverage(t *testing.T) {
	doc := loadOpenAPI(t)
	want := map[string]bool{}
	for _, item := range doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			switch method {
			case "get", "post", "put", "patch", "delete":
				want[op.(map[string]any)["operationId"].(string)] = true
			}
		}
	}
	var missing, extra []string
	for id := range want {
		if _, ok := operationMethods[id]; !ok {
			missing = append(missing, id)
		}
	}
	for id := range operationMethods {
		if !want[id] {
			extra = append(extra, id)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("missing %v, extra %v (run internal/gen/generate.py)", missing, extra)
	}
	client := reflect.ValueOf(NewClient(WithAPIKey("k")))
	for id, path := range operationMethods {
		service, method, _ := strings.Cut(path, ".")
		svc := client.Elem().FieldByName(service)
		if !svc.IsValid() || svc.IsNil() {
			t.Fatalf("%s: client has no service %s", id, service)
		}
		if !svc.MethodByName(method).IsValid() {
			t.Fatalf("%s: %s has no method %s", id, service, method)
		}
	}
}
