GO      = go
EXT     =

PLAKAR  ?= plakar
VERSION ?= v1.1.3

GOOS   := $(shell go env GOOS)
GOARCH := $(shell go env GOARCH)
PTAR   := postgresql_$(VERSION)_$(GOOS)_$(GOARCH).ptar

# Lint rules and tool versions come from PlakarKorp/QA at this version, as in CI.
QA_VERSION != cat .qa-version
QA_DIR     =  .qa/$(QA_VERSION)

all: build

build:
	${GO} build -v -o postgresqlImporter${EXT} ./plugin/importer
	${GO} build -v -o postgresqlExporter${EXT} ./plugin/exporter
	${GO} build -v -o postgresqlBinImporter${EXT} ./plugin/binimporter
	${GO} build -v -o postgresqlWALImporter${EXT} ./plugin/walimporter
	${GO} build -v -o postgresqlAWSImporter${EXT} ./plugin/awsimporter
	${GO} build -v -o postgresqlAWSExporter${EXT} ./plugin/awsexporter

package: build
	rm -f $(PTAR)
	$(PLAKAR) pkg create ./manifest.yaml $(VERSION)

uninstall:
	-$(PLAKAR) pkg rm postgresql

install: package
	$(PLAKAR) pkg add -allow-unsigned ./$(PTAR)

reinstall: uninstall install

# Start a throw-away PostgreSQL instance for restore testing.
# The restore hint is printed first since docker run blocks.
testdb:
	@echo "To restore a snapshot to this database:"
	@echo "  $(PLAKAR) destination rm mydb"
	@echo "  $(PLAKAR) destination add mydb postgres://postgres@localhost:9999 password=postgres"
	@echo "  $(PLAKAR) restore -to @mydb <snapid>"
	@echo ""
	docker run --rm -ti --name test -p 9999:5432 -e POSTGRES_PASSWORD=postgres postgres

test:
	${GO} test -v ./tests/...

lint: $(QA_DIR)/golangci.yml $(QA_DIR)/versions
	${GO} run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@`sed -n 's/^golangci-lint=//p' $(QA_DIR)/versions` \
		run --config $(QA_DIR)/golangci.yml ./...

validate: $(QA_DIR)/versions
	${GO} run github.com/PlakarKorp/pkg/cmd/validator@`sed -n 's/^validator=//p' $(QA_DIR)/versions` \
		-v repo .

$(QA_DIR)/golangci.yml $(QA_DIR)/versions:
	mkdir -p $(@D)
	curl -fsSL -o $@ https://raw.githubusercontent.com/PlakarKorp/QA/$(QA_VERSION)/integrations/$(@F)

clean:
	rm -f postgresqlImporter postgresqlExporter postgresqlBinImporter postgresqlWALImporter postgresqlAWSImporter postgresqlAWSExporter
	rm -rf .qa
