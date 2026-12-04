package main

import (
	"os"

	"github.com/PlakarKorp/integration-sdk/server"
	"github.com/PlakarKorp/integrations/xcp-ng/instance"
)

func main() {
	server.EntrypointExporter(instance.NewExporter, os.Args)
}
