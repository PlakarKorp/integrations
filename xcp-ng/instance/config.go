package instance

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/PlakarKorp/integration-xcp-ng/xcp-ng/xapi"
)

type Config struct {
	XAPI xapi.Config
}

// ParseConfig validates and parses a Config
func ParseConfig(params map[string]string) (*Config, error) {
	if params["xapi_url"] == "" {
		return nil, errors.New("xapi_url is required")
	}
	if params["xapi_username"] == "" {
		return nil, errors.New("xapi_username is required")
	}
	if params["xapi_password"] == "" {
		return nil, errors.New("xapi_password is required")
	}
	skipVerify, err := boolParam(params, "tls_insecure_no_verify")
	if err != nil {
		return nil, err
	}
	allowHTTP, err := boolParam(params, "insecure")
	if err != nil {
		return nil, err
	}
	if allowHTTP && skipVerify {
		return nil, errors.New("tls_insecure_no_verify is meaningless with insecure=true (no TLS to verify)")
	}

	return &Config{
		XAPI: xapi.Config{
			URL:                params["xapi_url"],
			User:               params["xapi_username"],
			Password:           params["xapi_password"],
			InsecureSkipVerify: skipVerify,
			AllowHTTP:          allowHTTP,
		},
	}, nil
}

// boolParam returns false for an unset param.
func boolParam(params map[string]string, name string) (bool, error) {
	v := params[name]
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("invalid %s %q: %w", name, v, err)
	}
	return b, nil
}
