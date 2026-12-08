package common

import (
	"errors"
	"fmt"
	"net"
	"path"
	"strings"
)

// movePort splits the port off a location host and gives it to the
// endpoint, unless the endpoint names its own. It returns the location
// hostname, the host to reach and the endpoint's hostname.
func movePort(locationHost, endpoint string) (hostname, host, endpointHostname string) {
	hostname = locationHost
	var port string
	if h, p, err := net.SplitHostPort(locationHost); err == nil {
		hostname, port = h, p
	}

	endpointHostname, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		endpointHostname = endpoint
		if port != "" {
			endpoint = net.JoinHostPort(endpoint, port)
		}
	}
	return hostname, endpoint, endpointHostname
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

	hostname, host, endpointHostname := movePort(locationHost, endpoint)
	hostname = strings.TrimSuffix(hostname, ".") // foo.bar.com. -> foo.bar.com
	bucket = strings.TrimSuffix(hostname, "."+endpointHostname)

	return bucket, host, nil
}

// PathStyleHost returns the host to reach and the location path of a
// path-style location. With an endpoint, a location host other than the
// endpoint is the bucket, and goes in front of the path.
func PathStyleHost(locationHost, locationPath, endpoint string) (string, string) {
	if endpoint == "" {
		return locationHost, locationPath
	}

	hostname, host, endpointHostname := movePort(locationHost, endpoint)
	if hostname != endpointHostname {
		locationPath = path.Join(hostname, locationPath)
	}
	return host, locationPath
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
