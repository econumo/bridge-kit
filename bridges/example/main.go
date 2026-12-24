// The example bridge: a bank that does not exist, with every kind of question.
package main

import (
	"github.com/econumo/bridge-kit/core"
	"github.com/econumo/bridge-kit/providers/fakebank"
)

func main() { core.Serve(fakebank.New().Services()...) }
