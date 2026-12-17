package integration_test

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if run, ok := builtinext.LookupProgram(os.Args[1]); ok {
			if err := run(context.Background(), "dev"); err != nil {
				panic(err)
			}
			return
		}
	}
	os.Exit(dbtest.Main(m))
}
