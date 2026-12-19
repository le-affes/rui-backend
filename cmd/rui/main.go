// Command rui starts only the isolated development server. Production mode is
// deliberately unavailable until authentication and distributed sessions exist.
package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"

	"rui/internal/devserver"
)

func main() {
	server, err := devserver.NewWithOrigin(os.Getenv("RUI_MODE"), os.Getenv("RUI_LISTEN"), os.Getenv("RUI_ALLOW_INSECURE_DEV_AUTH"), os.Getenv("RUI_DEV_BEARER"), os.Getenv("RUI_DEV_CORS_ORIGIN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "server configuration rejected:", err)
		os.Exit(1)
	}
	if err = server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintln(os.Stderr, "server stopped")
		os.Exit(1)
	}
}
