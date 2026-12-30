package contract_test

import (
	"os"
	"testing"

	"gchat-adapter/internal/fakes/wall"
)

func TestMain(m *testing.M) { os.Exit(wall.Run(m)) }
