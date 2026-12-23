// The example bridge: a bank that does not exist, with every kind of question.
package main

import (
	"github.com/econumo/econumo-bridges/core"
	"github.com/econumo/econumo-bridges/providers/fakebank"
)

func main() { core.Serve(fakebank.New().Services()...) }
