package main

import (
	"os"

	"github.com/PlakarKorp/integration-sdk/server"
	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/instance"
)

func main() {
	server.EntrypointImporter(instance.NewImporter, os.Args)
}
