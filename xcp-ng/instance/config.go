package instance

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"

	"github.com/PlakarKorp/integrations/xcp-ng/xapi"
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// ParseLocation returns the UUID of the VM to back up or restore onto from a
// location of the form xcp-ng-instance://<vm-uuid>.
func ParseLocation(location string) (string, error) {
	loc, err := url.Parse(location)
	if err != nil {
		return "", fmt.Errorf("invalid location: %w", err)
	}
	if !uuidRe.MatchString(loc.Host) {
		return "", fmt.Errorf("location must be %s://<vm-uuid>, got %q", protocolName, location)
	}
	return loc.Host, nil
}

// ParseConfig returns the XAPI connection settings from the importer params.
func ParseConfig(params map[string]string) (xapi.Config, error) {
	if params["xapi_url"] == "" {
		return xapi.Config{}, errors.New("xapi_url is required")
	}
	if params["xapi_username"] == "" {
		return xapi.Config{}, errors.New("xapi_username is required")
	}
	if params["xapi_password"] == "" {
		return xapi.Config{}, errors.New("xapi_password is required")
	}
	skipVerify, err := boolParam(params, "tls_insecure_no_verify")
	if err != nil {
		return xapi.Config{}, err
	}
	allowHTTP, err := boolParam(params, "insecure")
	if err != nil {
		return xapi.Config{}, err
	}
	if allowHTTP && skipVerify {
		return xapi.Config{}, errors.New("tls_insecure_no_verify is meaningless with insecure=true (no TLS to verify)")
	}

	return xapi.Config{
		URL:                params["xapi_url"],
		User:               params["xapi_username"],
		Password:           params["xapi_password"],
		InsecureSkipVerify: skipVerify,
		AllowHTTP:          allowHTTP,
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
