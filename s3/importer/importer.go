/*
 * Copyright (c) 2023 Gilles Chehade <gilles@poolp.org>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package importer

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/encrypt"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integration-sdk/exclude"
	"github.com/PlakarKorp/integration-sdk/location"
	"github.com/PlakarKorp/integrations/s3/common"
)

type S3Importer struct {
	minioClient *minio.Client

	bucket  string
	host    string
	scanDir string
	ssec    encrypt.ServerSide

	excludes *exclude.RuleSet
}

func init() {
	_ = integration.RegisterImporter("s3", 0, NewS3Importer)
}

func connect(endpoint string, region string, useSsl, insecure bool, accessKeyID, secretAccessKey string) (*minio.Client, error) {
	transport, err := minio.DefaultTransport(useSsl)
	if err != nil {
		return nil, err
	}

	if useSsl && insecure {
		transport.TLSClientConfig.InsecureSkipVerify = true
	}

	creds := credentials.NewChainCredentials(
		[]credentials.Provider{
			&credentials.Static{Value: credentials.Value{AccessKeyID: accessKeyID, SecretAccessKey: secretAccessKey, SessionToken: "", SignerType: credentials.SignatureV4}},
			&credentials.IAM{},
		},
	)

	client, err := minio.New(endpoint, &minio.Options{
		Creds:     creds,
		Secure:    useSsl,
		Transport: transport,
		Region:    region,
	})
	if err != nil {
		return nil, err
	}

	client.SetAppInfo("plakar", "v1.1.0")

	return client, nil
}

func NewS3Importer(ctx context.Context, opts *integration.Options, name string, config map[string]string) (integration.Importer, error) {
	target := config["location"]

	var accessKey string
	if tmp, ok := config["access_key"]; ok {
		accessKey = tmp
	}

	var secretAccessKey string
	if tmp, ok := config["secret_access_key"]; ok {
		secretAccessKey = tmp
	}

	useSsl := true
	if value, ok := config["use_tls"]; ok {
		tmp, err := strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("invalid use_tls value")
		}
		useSsl = tmp
	}

	insecure := false
	if value, ok := config["tls_insecure_no_verify"]; ok {
		tmp, err := strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("invalid tls_insecure_no_verify value")
		}
		insecure = tmp
	}

	virtualHost := false
	if value, ok := config["virtual_host"]; ok {
		tmp, err := strconv.ParseBool(value)
		if err != nil {
			return nil, errors.New("invalid virtual_host value")
		}
		virtualHost = tmp
	}

	endpoint := config["endpoint"]
	region := config["region"]

	var port string
	if tmp, ok := config["port"]; ok {
		port = tmp
	}

	var root string
	if tmp, ok := config["root"]; ok {
		root = tmp
	}

	var ssec encrypt.ServerSide
	if value, ok := config["sse_customer_key"]; ok && value != "" {
		keyBytes, err := base64.StdEncoding.DecodeString(value)
		if err != nil {
			return nil, fmt.Errorf("invalid sse_customer_key: must be base64-encoded: %w", err)
		}
		ssec, err = encrypt.NewSSEC(keyBytes)
		if err != nil {
			return nil, fmt.Errorf("invalid sse_customer_key: %w", err)
		}
	}

	parsed, err := url.Parse(target)
	if err != nil {
		return nil, err
	}

	var bucket, scanDir, host string
	if virtualHost {
		if endpoint == "" {
			return nil, errors.New("missing endpoint when virtual_host=true")
		}

		bucket, host, err = common.SplitVirtualHost(parsed.Host, endpoint)
		if err != nil {
			return nil, err
		}

		scanDir, err = common.VirtualHostPrefix(parsed.Path, root)
		if err != nil {
			return nil, err
		}
	} else {
		host, parsed.Path, err = common.PathStyleHost(parsed.Host, parsed.Path, endpoint)
		if err != nil {
			return nil, err
		}

		bucket, scanDir, err = common.SplitPathStyle(parsed.Path, root)
		if err != nil {
			return nil, err
		}
	}

	host = common.WithPort(host, port)

	if bucket == "" || host == "" {
		return nil, errors.New("failed to parse the location: bucket name or host name are empty")
	}

	if !strings.HasPrefix(scanDir, "/") {
		scanDir = "/" + scanDir
	}

	excludes := exclude.NewRuleSet()
	if err := excludes.AddRulesFromArray(opts.Excludes); err != nil {
		return nil, fmt.Errorf("failed to setup exclude rules: %w", err)
	}

	conn, err := connect(host, region, useSsl, insecure, accessKey, secretAccessKey)
	if err != nil {
		return nil, err
	}

	return &S3Importer{
		bucket:      bucket,
		scanDir:     scanDir,
		minioClient: conn,
		host:        host,
		ssec:        ssec,
		excludes:    excludes,
	}, nil
}

func (p *S3Importer) Root() string          { return p.scanDir }
func (p *S3Importer) Origin() string        { return path.Join(p.host, p.bucket) }
func (p *S3Importer) Type() string          { return "s3" }
func (p *S3Importer) Flags() location.Flags { return 0 }

func (p *S3Importer) Ping(ctx context.Context) error {
	ok, err := p.minioClient.BucketExists(ctx, p.bucket)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("bucket does not exist")
	}
	return nil
}

func (p *S3Importer) Import(ctx context.Context, records chan<- *integration.Record, results <-chan *integration.Result) (map[string]string, error) {
	defer close(records)

	listopts := minio.ListObjectsOptions{
		Prefix:    strings.TrimPrefix(p.scanDir, "/"),
		Recursive: true,
	}
	var err error
	for object := range p.minioClient.ListObjects(ctx, p.bucket, listopts) {
		if object.Err != nil {
			err = object.Err
			continue // per documentation, we have to drain the channel
		}

		// Some backend actually return _folders_, which they
		// shouldn't so just skip over those.
		if strings.HasSuffix(object.Key, "/") {
			continue
		}

		if p.isExcluded(object.Key) {
			continue
		}

		fi := integration.FileInfo{
			Lname:    path.Base("/" + object.Key),
			Lsize:    object.Size,
			Lmode:    0o700,
			LmodTime: object.LastModified,
			Ldev:     1,
		}

		records <- integration.NewRecord("/"+object.Key, "", fi, nil, func() (io.ReadCloser, error) {
			return p.minioClient.GetObject(ctx, p.bucket, object.Key, minio.GetObjectOptions{ServerSideEncryption: p.ssec})
		})
	}

	return nil, err
}

// isExcluded matches key the way the fs importer walks a tree: S3 lists
// no directories, so each parent prefix is checked as one, and an
// excluded parent drops the key even if a later rule re-includes it.
func (p *S3Importer) isExcluded(key string) bool {
	if len(p.excludes.Rules) == 0 {
		return false
	}
	for i, c := range key {
		if c == '/' && p.excludes.IsExcluded(key[:i], true) {
			return true
		}
	}
	return p.excludes.IsExcluded(key, false)
}

func (p *S3Importer) Close(ctx context.Context) error {
	return nil
}
