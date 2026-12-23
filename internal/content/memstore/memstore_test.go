package memstore_test

import (
	"testing"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/content/memstore"
)

func TestStore(t *testing.T) {
	contenttest.Run(t, func(*testing.T) content.Store { return memstore.New() })
}
