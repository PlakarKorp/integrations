package main

import (
	"os"

	"github.com/PlakarKorp/integration-sdk/server"
	"github.com/PlakarKorp/integrations/xcp-ng/instance"
)

func main() {
	server.EntrypointImporter(instance.NewImporter, os.Args)
}
