package instance

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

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

// SpawnLocation is the host part of the location that restores to a new VM.
const SpawnLocation = "spawn"

// ParseRestoreLocation is ParseLocation, but returns "" for
// xcp-ng-instance://spawn.
func ParseRestoreLocation(location string) (string, error) {
	if location == protocolName+"://"+SpawnLocation {
		return "", nil
	}
	return ParseLocation(location)
}

const (
	nicModeParam  = "network_adapter_restore_mode"
	macParam      = "restore_mac_address"
	mappingParam  = "network_mapping"
	recoveryParam = "network_recovery_uuid"
	orphansParam  = "delete_orphan_disks"
	shutdownParam = "shutdown_vm"
	forceParam    = "force_shutdown"
)

// NICMode says what a restore does with the NICs of the VM.
type NICMode string

const (
	// NICModePreserve recreates every NIC, and fails if one of their
	// networks is missing.
	NICModePreserve NICMode = "preserve"
	// NICModeDisconnected recreates every NIC, but lets no traffic through.
	NICModeDisconnected NICMode = "disconnected"
	// NICModeRemove restores the VM without NICs.
	NICModeRemove NICMode = "remove"
)

// SpawnOptions are the choices for a restore to a new VM.
type SpawnOptions struct {
	// SRUUID is the SR for the disks, the pool's default one if empty.
	SRUUID  string
	NICMode NICMode
	// NewMACs gives the NICs new MACs instead of the original ones.
	NewMACs bool
	// NetworkMapping is the UUID of the network to use, by the UUID or name
	// of the original one.
	NetworkMapping map[string]string
	// RecoveryNetwork is the UUID of the network for all NICs, whatever
	// their original one and NetworkMapping.
	RecoveryNetwork string
	// VMName is the name of the new VM, the original's if empty.
	VMName string
	// StartVM starts the VM once it is restored.
	StartVM bool
}

// Params that only one kind of restore uses, with their default.
var (
	spawnParams = map[string]string{
		"sr_uuid":     "",
		"vm_name":     "",
		nicModeParam:  string(NICModePreserve),
		macParam:      "true",
		mappingParam:  "",
		recoveryParam: "",
	}
	inPlaceParams = map[string]string{orphansParam: "false", shutdownParam: "false", forceParam: "false"}
)

// validateRestoreParams refuses the params that the restore would ignore: those
// for a new VM when restoring onto vmUUID, and the reverse when it is empty.
// Their defaults are fine, as they may have been filled in from the schema.
func validateRestoreParams(vmUUID string, params map[string]string) error {
	unused, target := spawnParams, "an existing vm"
	if vmUUID == "" {
		unused, target = inPlaceParams, "a new vm"
	}
	for _, name := range slices.Sorted(maps.Keys(unused)) {
		if value := params[name]; value != "" && value != unused[name] {
			return fmt.Errorf("%s=%s cannot be used when restoring to %s", name, value, target)
		}
	}
	return nil
}

// ParseSpawnOptions returns the spawn options from the exporter params.
func ParseSpawnOptions(params map[string]string) (SpawnOptions, error) {
	opts := SpawnOptions{SRUUID: params["sr_uuid"], NICMode: NICMode(params[nicModeParam]), VMName: params["vm_name"]}
	if opts.SRUUID != "" && !uuidRe.MatchString(opts.SRUUID) {
		return SpawnOptions{}, fmt.Errorf("invalid sr_uuid %q", opts.SRUUID)
	}
	var err error
	if opts.StartVM, err = boolParam(params, "start_vm"); err != nil {
		return SpawnOptions{}, err
	}
	if value := params[mappingParam]; value != "" {
		if opts.NetworkMapping, err = parseNetworkMapping(value); err != nil {
			return SpawnOptions{}, err
		}
	}
	if params[macParam] != "" {
		restoreMACs, err := boolParam(params, macParam)
		if err != nil {
			return SpawnOptions{}, err
		}
		opts.NewMACs = !restoreMACs
	}
	opts.RecoveryNetwork = params[recoveryParam]
	if opts.RecoveryNetwork != "" && !uuidRe.MatchString(opts.RecoveryNetwork) {
		return SpawnOptions{}, fmt.Errorf("invalid %s %q", recoveryParam, opts.RecoveryNetwork)
	}
	if opts.RecoveryNetwork != "" && opts.NICMode == NICModeRemove {
		return SpawnOptions{}, fmt.Errorf("%s is meaningless with %s=%s", recoveryParam, nicModeParam, NICModeRemove)
	}
	switch opts.NICMode {
	case "":
		opts.NICMode = NICModePreserve
	case NICModePreserve, NICModeDisconnected, NICModeRemove:
	default:
		return SpawnOptions{}, fmt.Errorf("%s must be %s, %s or %s, got %q", nicModeParam, NICModePreserve, NICModeDisconnected, NICModeRemove, opts.NICMode)
	}
	return opts, nil
}

// parseNetworkMapping parses <uuid or name>=<uuid>[,...].
func parseNetworkMapping(value string) (map[string]string, error) {
	mapping := map[string]string{}
	for _, entry := range strings.Split(value, ",") {
		i := strings.LastIndex(entry, "=") // a name may contain one
		if i < 0 {
			return nil, fmt.Errorf("%s: %q is not <network uuid or name>=<network uuid>", mappingParam, entry)
		}
		from, to := strings.TrimSpace(entry[:i]), strings.TrimSpace(entry[i+1:])
		if from == "" || !uuidRe.MatchString(to) {
			return nil, fmt.Errorf("%s: %q is not <network uuid or name>=<network uuid>", mappingParam, entry)
		}
		if _, ok := mapping[from]; ok {
			return nil, fmt.Errorf("%s: %q is there twice", mappingParam, from)
		}
		mapping[from] = to
	}
	return mapping, nil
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
