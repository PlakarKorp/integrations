package etcd

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/location"
	clientv3 "go.etcd.io/etcd/client/v3"
)

func init() {
	_ = integration.RegisterImporter("etcd", 0, NewImporter)
	_ = integration.RegisterImporter("etcd+http", 0, NewImporter)
	_ = integration.RegisterImporter("etcd+https", 0, NewImporter)
}

type etcd struct {
	client *clientv3.Client
	maint  clientv3.Maintenance
	origin string
}

func NewImporter(ctx context.Context, opts *integration.Options, proto string, config map[string]string) (integration.Importer, error) {
	plaintext := false
	if v := config["plaintext"]; v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid plaintext value %q", v)
		}
		plaintext = b
	}

	location := endpoint(proto, config["location"], plaintext)

	// extract the "hostname" from location, needed for Origin(),
	// i.e. metadata.
	origin := location
	if _, rest, found := strings.Cut(origin, "://"); found {
		origin = rest
	}
	origin, _, _ = strings.Cut(origin, "/")

	endpoints := []string{location}
	if es, ok := config["endpoints"]; ok {
		endpoints = strings.Split(es, ",")
	}

	tlsConfig, err := etcdTLS(config)
	if err != nil {
		return nil, err
	}

	client, err := clientv3.New(clientv3.Config{
		Endpoints:   endpoints,
		Username:    config["username"],
		Password:    config["password"],
		DialTimeout: 30 * time.Second,
		TLS:         tlsConfig,
	})
	if err != nil {
		return nil, err
	}

	return &etcd{
		client: client,
		maint:  clientv3.NewMaintenance(client),
		origin: origin,
	}, nil
}

func (e *etcd) Origin() string        { return e.origin }
func (e *etcd) Type() string          { return "etcd" }
func (e *etcd) Root() string          { return "/" }
func (e *etcd) Flags() location.Flags { return location.FLAG_NEEDACK | location.FLAG_NOCACHE }

func (e *etcd) Ping(ctx context.Context) error {
	// maybe we can even avoid this since NewImporter already does
	// the connection.
	_, err := e.maint.Status(ctx, "health")
	return err
}

func (e *etcd) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	dump := func() (io.ReadCloser, error) {
		return e.maint.Snapshot(ctx)
	}

	finfo := integration.FileInfo{
		Lname:    "dump",
		Lsize:    -1,
		Lmode:    0o644,
		LmodTime: time.Now(), // XXX
	}

	records <- integration.NewRecord("/dump", "", finfo, nil, dump)
	res := <-results // wait for the ack
	return nil, res.Err
}

func (e *etcd) Close(ctx context.Context) error {
	return e.client.Close()
}

func endpoint(proto, location string, plaintext bool) string {
	switch proto {
	case "etcd":
		scheme := "https"
		if plaintext {
			scheme = "http"
		}
		return scheme + strings.TrimPrefix(location, proto)
	case "etcd+http", "etcd+https":
		return strings.TrimPrefix(location, "etcd+")
	}
	return location
}
