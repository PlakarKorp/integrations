package main

import (
	"os"

	"github.com/PlakarKorp/integration-sdk/server"
	"github.com/PlakarKorp/integrations/postgresql/walimporter"
)

func main() {
	server.EntrypointImporter(walimporter.NewWALImporter, os.Args)
}
