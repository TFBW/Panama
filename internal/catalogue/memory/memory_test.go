package memory_test

import (
	"testing"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/cataloguetest"
	"github.com/TFBW/Panama/internal/catalogue/memory"
)

func TestCatalogue(t *testing.T) {
	cataloguetest.Run(t, func(*testing.T) catalogue.Catalogue { return memory.New() })
}
