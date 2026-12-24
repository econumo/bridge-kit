// The SimpleFIN bridge: banks in the US and Canada, through the user's own
// account at SimpleFIN Bridge.
package main

import (
	"cmp"
	"log/slog"
	"os"
	"strconv"

	"github.com/econumo/econumo-bridges/core"
	"github.com/econumo/econumo-bridges/providers/simplefin"
)

func main() {
	withSearch, err := strconv.ParseBool(cmp.Or(os.Getenv("SIMPLEFIN_SEARCH"), "false"))
	if err != nil {
		slog.Error("SIMPLEFIN_SEARCH must be true or false")
		os.Exit(1)
	}
	core.Serve(simplefin.Service(withSearch))
}
