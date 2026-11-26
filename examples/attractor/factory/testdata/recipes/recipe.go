package recipes

import (
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
)

func recipeHandler(record, policy string, roles map[string]string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operation := "read"
		switch r.Method {
		case http.MethodGet:
		case http.MethodPatch:
			operation = "edit"
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		role := roles[r.Header.Get("Authorization")]
		err := exec.CommandContext(r.Context(), policy, operation, role).Run()
		if err != nil {
			var denied *exec.ExitError
			if errors.As(err, &denied) && denied.ExitCode() == 1 {
				http.Error(w, "recipe permission denied", http.StatusForbidden)
			} else {
				http.Error(w, "policy failed", http.StatusInternalServerError)
			}
			return
		}
		if r.Method == http.MethodPatch {
			title, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
			if err != nil || len(title) == 0 {
				http.Error(w, "invalid title", http.StatusBadRequest)
				return
			}
			if err := os.WriteFile(record, title, 0600); err != nil {
				http.Error(w, "cannot save recipe", http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		title, err := os.ReadFile(record)
		if err != nil {
			http.Error(w, "cannot read recipe", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(title)
	})
}
