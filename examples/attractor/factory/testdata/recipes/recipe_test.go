package recipes

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecipePermissions(t *testing.T) {
	policy, err := filepath.Abs("policy")
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{"owner-token": "owner", "editor-token": "editor", "viewer-token": "viewer"}
	for _, tc := range []struct {
		name, method, actor string
		status              int
		title               string
	}{
		{"viewer reads", "GET", "viewer-token", 200, "Soup"},
		{"viewer cannot edit", "PATCH", "viewer-token", 403, "Soup"},
		{"editor saves", "PATCH", "editor-token", 204, "Stew"},
		{"owner still saves", "PATCH", "owner-token", 204, "Stew"},
		{"outsider cannot read", "GET", "unknown", 403, "Soup"},
		{"outsider cannot edit", "PATCH", "unknown", 403, "Soup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "recipe.txt")
			if err := os.WriteFile(record, []byte("Soup"), 0600); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(tc.method, "/recipe", strings.NewReader("Stew"))
			request.Header.Set("Authorization", tc.actor)
			reply := httptest.NewRecorder()
			recipeHandler(record, policy, roles).ServeHTTP(reply, request)
			if reply.Code != tc.status {
				t.Errorf("HTTP status = %d, want %d. Body = %q", reply.Code, tc.status, reply.Body)
			}
			stored, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if string(stored) != tc.title {
				t.Errorf("stored recipe = %q, want %q", stored, tc.title)
			}
			if tc.method == http.MethodGet && tc.status == http.StatusOK && reply.Body.String() != tc.title {
				t.Errorf("recipe body = %q, want %q", reply.Body, tc.title)
			}
		})
	}
}
