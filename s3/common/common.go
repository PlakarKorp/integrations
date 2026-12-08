package common

import (
	"errors"
	"fmt"
	"net"
	"path"
	"strings"
)

func splitHostPort(hostport string) (host, port string) {
	if host, port, err := net.SplitHostPort(hostport); err == nil {
		return host, port
	}
	return hostport, ""
}

// locationHostname returns the location host without its port
func locationHostname(locationHost, endpoint string) (string, error) {
	hostname, port := splitHostPort(locationHost)
	if _, endpointPort := splitHostPort(endpoint); port == "" || port == endpointPort {
		return hostname, nil
	}
	return "", fmt.Errorf("location port %s is not the endpoint's: set it in the endpoint or the port field", port)
}

func SplitVirtualHost(locationHost, endpoint string) (bucket, host string, err error) {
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

	hostname, err := locationHostname(locationHost, endpoint)
	if err != nil {
		return "", "", err
	}
	hostname = strings.TrimSuffix(hostname, ".") // foo.bar.com. -> foo.bar.com
	endpointHostname, _ := splitHostPort(endpoint)
	bucket = strings.TrimSuffix(hostname, "."+endpointHostname)

	return bucket, endpoint, nil
}

func PathStyleHost(locationHost, locationPath, endpoint string) (string, string, error) {
	if endpoint == "" {
		return locationHost, locationPath, nil
	}

	hostname, err := locationHostname(locationHost, endpoint)
	if err != nil {
		return "", "", err
	}
	if endpointHostname, _ := splitHostPort(endpoint); hostname == endpointHostname {
		return endpoint, locationPath, nil
	}
	return endpoint, path.Join(hostname, locationPath), nil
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
