package common

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

func SplitVirtualHost(locationHost, endpoint string) (bucket, host string, err error) {
	// A port in the location is the endpoint's, not part of the bucket name.
	hostname := locationHost
	var port string
	if h, p, splitErr := net.SplitHostPort(locationHost); splitErr == nil {
		hostname, port = h, p
	}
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

	// An endpoint that names its own port keeps it.
	endpointHost, _, splitErr := net.SplitHostPort(endpoint)
	if splitErr != nil {
		endpointHost = endpoint
		if port != "" {
			endpoint = net.JoinHostPort(endpoint, port)
		}
	}

	bucket = strings.TrimSuffix(hostname, "."+endpointHost) // foo.bar.com. -> foo.bar.com

	return bucket, endpoint, nil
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
