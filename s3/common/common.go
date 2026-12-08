package common

import (
	"errors"
	"fmt"
	"net"
	"path"
	"strings"
)

func SplitVirtualHost(hostname, endpoint string) (bucket, host string, err error) {
	hostname = strings.TrimSuffix(hostname, ".") // foo.bar.com. -> foo.bar.com

	// sanitize the endpoint
	// we want to be able to compare it with the end of the hostname,
	// so we need to remove any protocol, trailing slash and leading dot.
	endpoint = strings.TrimSpace(endpoint)
	endpoint = strings.TrimPrefix(endpoint, "https://")
	endpoint = strings.TrimPrefix(endpoint, "http://")
	endpoint = strings.TrimSuffix(endpoint, "/")
	endpoint = strings.TrimPrefix(endpoint, ".")

	if endpoint == "" {
		return "", "", errors.New("empty endpoint")
	}

	bucket = strings.TrimSuffix(hostname, "."+endpoint) // foo.bar.com. -> foo.bar.com

	return bucket, endpoint, nil
}

func PathStyleHost(locationHost, locationPath, endpoint string) (string, string) {
	if endpoint == "" || locationHost == endpoint {
		return locationHost, locationPath
	}
	return endpoint, path.Join(locationHost, locationPath)
}

// WithPort returns host with port, unless port is empty or the host names its
// own. The endpoint's port then wins over the port field to avoid breaking
// existing configs, but that conflict should be an error.
func WithPort(host, port string) string {
	if port == "" {
		return host
	}
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	return host + ":" + port
}

// VirtualHostPrefix returns the prefix of a virtual-host location, where the
// bucket is in the hostname. The location path and root may both carry the
// prefix, but must then agree.
func VirtualHostPrefix(locationPath, root string) (string, error) {
	locationPrefix := strings.Trim(locationPath, "/")
	rootPrefix := strings.Trim(root, "/")
	if locationPrefix != "" && rootPrefix != "" && locationPrefix != rootPrefix {
		return "", fmt.Errorf("location path %q conflicts with root %q", locationPath, root)
	}
	if rootPrefix != "" {
		return rootPrefix, nil
	}
	return locationPrefix, nil
}

// SplitPathStyle returns the bucket and the prefix of a path-style location.
// The location path names the bucket and root is the prefix inside it. A root
// that starts with that bucket, or a location without a bucket, keeps the
// older reading of root as /<bucket>/<prefix>.
func SplitPathStyle(locationPath, root string) (bucket, prefix string, err error) {
	bucket, prefix, _ = strings.Cut(strings.TrimPrefix(locationPath, "/"), "/")
	rootPath := strings.Trim(root, "/")
	if rootPath == "" {
		return bucket, prefix, nil
	}

	rootBucket, rootPrefix, _ := strings.Cut(strings.TrimPrefix(root, "/"), "/")
	if bucket == "" || rootBucket == bucket {
		return rootBucket, rootPrefix, nil
	}

	if locationPrefix := strings.Trim(prefix, "/"); locationPrefix != "" && locationPrefix != rootPath {
		return "", "", fmt.Errorf("location path %q conflicts with root %q", locationPath, root)
	}
	return bucket, strings.TrimPrefix(root, "/"), nil
}
