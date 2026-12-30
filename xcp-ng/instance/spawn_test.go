package instance_test

import (
	"context"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/instance"
	"github.com/PlakarKorp/integrations/xcp-ng/xapi/simulator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	diskFile = "/block-storage/disk-0/disk.raw"
	dataFile = "/block-storage/disk-1/disk.raw"
)

// backup returns the files of a backup of a VM with two disks, a CD drive
// and a NIC on network "prod". record overrides fields of the VM.
func backup(t *testing.T, record map[string]any) map[string]string {
	t.Helper()
	sim := simulator.New(t)
	fields := map[string]any{
		"VCPUs_max":       4,
		"HVM_boot_params": map[string]string{"order": "c", "firmware": "uefi"},
		"NVRAM":           map[string]string{"EFI-variables": "vars"},
		"affinity":        sim.Master.Ref,
		"bios_strings":    map[string]string{"bios-vendor": "Dell Inc.", "bios-version": "", "oem-1": "Xen"},
	}
	maps.Copy(fields, record)
	vm := sim.AddVM(simulator.VM{
		NameLabel: "web-01",
		Disks:     []simulator.Disk{{NameLabel: "root", Contents: []byte(diskContents)}, {NameLabel: "data", Contents: []byte("data")}},
		CDs:       []simulator.CD{{}},
		VIFs:      []simulator.VIF{{MAC: "aa:bb:cc:dd:ee:ff", Network: sim.AddNetwork(simulator.Network{NameLabel: "prod"}).Object}},
		Record:    fields,
	})
	return backupVM(t, sim, vm)
}

// backupVM returns the files of a backup of vm.
func backupVM(t *testing.T, sim *simulator.Simulator, vm simulator.VMObjects) map[string]string {
	t.Helper()
	imp := newImporter(t, sim, vm.UUID)
	files, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))
	return files
}

// spawnVM restores files to a new VM, with params changed by edit.
func spawnVM(ctx context.Context, t *testing.T, sim *simulator.Simulator, files map[string]string, edit map[string]string) error {
	t.Helper()
	return restoreTo(ctx, t, sim, "spawn", files, edit)
}

// restoreTo restores files to a VM, or to "spawn", with params changed by
// edit, sending them in path order as plakar 1.1.8 does. Later versions send
// the files at the root first.
func restoreTo(ctx context.Context, t *testing.T, sim *simulator.Simulator, target string, files map[string]string, edit map[string]string) error {
	t.Helper()
	p := params(sim, target, simulator.Password)
	maps.Copy(p, edit)
	exp, err := instance.NewExporter(ctx, &integration.Options{}, "xcp-ng-instance", p)
	require.NoError(t, err)
	defer func() { require.NoError(t, exp.Close(context.Background())) }()

	names := slices.Sorted(maps.Keys(files))
	records := make(chan *integration.Record, len(names))
	for _, name := range names {
		records <- &integration.Record{
			Pathname: name,
			FileInfo: integration.FileInfo{Lname: path.Base(name), Lsize: int64(len(files[name])), Lmode: 0o600},
			Reader:   io.NopCloser(strings.NewReader(files[name])),
		}
	}
	close(records)
	results := make(chan *integration.Result, len(names))
	return exp.Export(ctx, nil, records, results)
}

// drPool is a pool that has never seen the VM, with a network of the same
// name.
func drPool(t *testing.T) (*simulator.Simulator, simulator.NetworkObjects) {
	t.Helper()
	instance.SetRetryDelay(t, 0)
	sim := simulator.New(t)
	return sim, sim.AddNetwork(simulator.Network{NameLabel: "prod"})
}

func requireNothingLeft(t *testing.T, sim *simulator.Simulator) {
	t.Helper()
	require.Empty(t, sim.Refs("VM"))
	require.Empty(t, sim.Refs("VDI"))
	require.Empty(t, sim.Refs("task"))
}

func TestSpawn(t *testing.T) {
	sim, prod := drPool(t)

	require.NoError(t, spawnVM(context.Background(), t, sim, backup(t, nil), nil))

	require.Len(t, sim.Refs("VM"), 1)
	vm := sim.Record(sim.Refs("VM")[0])
	assert.Equal(t, "web-01", vm["name_label"])
	assert.Equal(t, "Halted", vm["power_state"])
	assert.EqualValues(t, 4, vm["VCPUs_max"])
	assert.Equal(t, map[string]any{"order": "c", "firmware": "uefi"}, vm["HVM_boot_params"])
	assert.Equal(t, map[string]any{"EFI-variables": "vars"}, vm["NVRAM"])
	assert.Equal(t, map[string]any{"bios-vendor": "Dell Inc."}, vm["bios_strings"])
	assert.Equal(t, simulator.NullRef, vm["affinity"])

	vbds := vm["VBDs"].([]any)
	require.Len(t, vbds, 2)
	for i, want := range []struct {
		name, contents string
		bootable       bool
	}{{"root", diskContents, true}, {"data", "data", false}} {
		vbd := sim.Record(vbds[i].(string))
		vdi := vbd["VDI"].(string)
		assert.Equal(t, string(rune('0'+i)), vbd["userdevice"])
		assert.Equal(t, want.bootable, vbd["bootable"])
		assert.Equal(t, want.name, sim.Record(vdi)["name_label"])
		assert.Equal(t, want.contents, string(sim.Contents(vdi)))
	}

	vifs := vm["VIFs"].([]any)
	require.Len(t, vifs, 1)
	vif := sim.Record(vifs[0].(string))
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", vif["MAC"])
	assert.Equal(t, prod.Ref, vif["network"])
}

func TestSpawnOnTheChosenSR(t *testing.T) {
	sim, _ := drPool(t)
	sr := sim.AddSR(simulator.SR{NameLabel: "dr"})

	require.NoError(t, spawnVM(context.Background(), t, sim, backup(t, nil), map[string]string{"sr_uuid": sr.UUID}))

	require.Len(t, sim.Record(sr.Ref)["VDIs"], 2)
}

func TestSpawnWithAnotherName(t *testing.T) {
	sim, _ := drPool(t)

	require.NoError(t, spawnVM(context.Background(), t, sim, backup(t, nil), map[string]string{"vm_name": `web-01 "rehearsal"`}))

	require.Equal(t, `web-01 "rehearsal"`, sim.Record(sim.Refs("VM")[0])["name_label"])
}

func TestSpawnAndStart(t *testing.T) {
	sim, prod := drPool(t)
	// Neither is on the network at the same time as the restored VM.
	other := sim.AddNetwork(simulator.Network{NameLabel: "other"})
	sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: "aa:bb:cc:dd:ee:ff", Network: other.Object}}})
	halted := sim.AddVM(simulator.VM{
		VIFs:   []simulator.VIF{{MAC: "aa:bb:cc:dd:ee:ff", Network: prod.Object}},
		Record: map[string]any{"power_state": "Halted"},
	})

	require.NoError(t, spawnVM(context.Background(), t, sim, backup(t, nil), map[string]string{"start_vm": "true"}))

	started := sim.CallsTo("VM.start")
	require.Len(t, started, 1)
	require.NotEqual(t, halted.Ref, started[0][0])
	require.Equal(t, "Running", sim.Record(started[0][0].(string))["power_state"])
}

func TestSpawnRefusesToStartWithAMACInUse(t *testing.T) {
	sim, prod := drPool(t)
	original := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: "AA:BB:CC:DD:EE:FF", Network: prod.Object}}})
	files := backup(t, nil)

	err := spawnVM(context.Background(), t, sim, files, map[string]string{"start_vm": "true"})

	require.ErrorContains(t, err, "nic 0: mac aa:bb:cc:dd:ee:ff is in use by a running vm on its network")
	require.Empty(t, sim.CallsTo("VDI.create"))
	require.Equal(t, []string{original.Ref}, sim.Refs("VM"))

	require.NoError(t, spawnVM(context.Background(), t, sim, files, nil), "halted, they can share a mac")
}

// NICs with the same MAC on two networks can end up on the same one.
func TestSpawnRefusesToStartWithAMACTwice(t *testing.T) {
	source := simulator.New(t)
	vm := simulator.VM{Disks: []simulator.Disk{{Contents: []byte("root")}}}
	for _, mac := range []string{"aa:bb:cc:dd:ee:ff", "AA:BB:CC:DD:EE:FF"} {
		network := source.AddNetwork(simulator.Network{NameLabel: "prod"})
		vm.VIFs = append(vm.VIFs, simulator.VIF{MAC: mac, Network: network.Object})
	}
	files := backupVM(t, source, source.AddVM(vm))
	sim, _ := drPool(t)

	err := spawnVM(context.Background(), t, sim, files, map[string]string{"start_vm": "true"})

	require.ErrorContains(t, err, "nics 0 and 1 have the same mac on the same network")
	require.Empty(t, sim.CallsTo("VDI.create"))

	require.NoError(t, spawnVM(context.Background(), t, sim, files, nil), "halted, they can share a mac")
}

// A VM that is restored stays, whatever happens to its start.
func TestSpawnKeepsAVMThatDoesNotStart(t *testing.T) {
	for name, tc := range map[string]struct {
		setup   func(*simulator.Simulator, simulator.NetworkObjects)
		wantErr string
	}{
		"start fails": {
			func(sim *simulator.Simulator, _ simulator.NetworkObjects) {
				sim.Fail("VM.start", simulator.Always, "HOST_NOT_ENOUGH_FREE_MEMORY")
			}, "HOST_NOT_ENOUGH_FREE_MEMORY",
		},
		"original started meanwhile": {
			func(sim *simulator.Simulator, prod simulator.NetworkObjects) {
				sim.Intercept("VM.create", func(params []any, next simulator.Handler) (any, error) {
					sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: "aa:bb:cc:dd:ee:ff", Network: prod.Object}}})
					return next(params)
				})
			}, "in use by a running vm",
		},
	} {
		t.Run(name, func(t *testing.T) {
			sim, prod := drPool(t)
			tc.setup(sim, prod)

			err := spawnVM(context.Background(), t, sim, backup(t, nil), map[string]string{"start_vm": "true", "vm_name": "restored"})

			require.ErrorContains(t, err, "restored, but not started")
			require.ErrorContains(t, err, tc.wantErr)
			require.Empty(t, sim.CallsTo("VM.destroy"))
			require.Empty(t, sim.CallsTo("VDI.destroy"))
			for _, ref := range sim.Refs("VM") {
				if vm := sim.Record(ref); vm["name_label"] == "restored" {
					require.Len(t, vm["VBDs"], 2)
					require.Equal(t, "Halted", vm["power_state"])
				}
			}
		})
	}
}

func TestSpawnWithNewMACs(t *testing.T) {
	sim, prod := drPool(t)
	files := backup(t, map[string]any{"other_config": map[string]string{"mac_seed": "seed", "owner": "ops"}})
	// The MAC XAPI generates from the seed of the original.
	require.NoError(t, spawnVM(context.Background(), t, sim, map[string]string{
		"/.vm-config.json": files["/.vm-config.json"],
		"/.nics.json":      strings.Replace(files["/.nics.json"], "aa:bb:cc:dd:ee:ff", "", 1),
		"/.disks.json":     "[]",
	}, nil))
	original := sim.Record(sim.Record(prod.Ref)["VIFs"].([]any)[0].(string))["MAC"].(string)
	files["/.nics.json"] = strings.Replace(files["/.nics.json"], "aa:bb:cc:dd:ee:ff", original, 1)
	sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: original, Network: prod.Object}}}) // runs

	require.NoError(t, spawnVM(context.Background(), t, sim, files, map[string]string{"restore_mac_address": "false", "start_vm": "true"}))

	vm := sim.Record(sim.CallsTo("VM.start")[0][0].(string))
	mac := sim.Record(vm["VIFs"].([]any)[0].(string))["MAC"]
	assert.NotEmpty(t, mac)
	assert.NotEqual(t, original, mac)
	assert.Equal(t, "ops", vm["other_config"].(map[string]any)["owner"])
}

func TestSpawnWithDisconnectedNICs(t *testing.T) {
	sim, prod := drPool(t)
	original := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: "aa:bb:cc:dd:ee:ff", Network: prod.Object}}}) // runs

	require.NoError(t, spawnVM(context.Background(), t, sim, backup(t, nil), map[string]string{"network_adapter_restore_mode": "disconnected", "start_vm": "true"}))

	vm := sim.Record(sim.CallsTo("VM.start")[0][0].(string))
	vif := sim.Record(vm["VIFs"].([]any)[0].(string))
	assert.Equal(t, "disabled", vif["locking_mode"])
	assert.Equal(t, "aa:bb:cc:dd:ee:ff", vif["MAC"])
	assert.Equal(t, prod.Ref, vif["network"])
	assert.Equal(t, "network_default", sim.Record(original.VIFs[0].Ref)["locking_mode"])
}

func TestSpawnOnAnotherNetwork(t *testing.T) {
	sim, prod := drPool(t)
	dr := sim.AddNetwork(simulator.Network{NameLabel: "dr"})
	files := backup(t, nil)

	require.NoError(t, spawnVM(context.Background(), t, sim, files, map[string]string{"network_mapping": "prod=" + dr.UUID + ",unused=" + prod.UUID}))

	require.Len(t, sim.Record(dr.Ref)["VIFs"], 1)
	require.Empty(t, sim.Record(prod.Ref)["VIFs"])

	created := len(sim.CallsTo("VDI.create"))
	err := spawnVM(context.Background(), t, sim, files, map[string]string{"network_mapping": "prod=" + vmUUID})
	require.ErrorContains(t, err, vmUUID)
	require.Len(t, sim.CallsTo("VDI.create"), created)
}

func TestSpawnOnTheRecoveryNetwork(t *testing.T) {
	source := simulator.New(t)
	var vifs []simulator.VIF
	for i, name := range []string{"prod", "mapped", "missing"} {
		network := source.AddNetwork(simulator.Network{NameLabel: name})
		vifs = append(vifs, simulator.VIF{MAC: fmt.Sprintf("aa:bb:cc:dd:ee:0%d", i), Network: network.Object})
	}
	files := backupVM(t, source, source.AddVM(simulator.VM{Disks: []simulator.Disk{{Contents: []byte("root")}}, VIFs: vifs}))
	sim, prod := drPool(t)
	other := sim.AddNetwork(simulator.Network{NameLabel: "other"})
	recovery := sim.AddNetwork(simulator.Network{NameLabel: "recovery"})
	original := sim.AddVM(simulator.VM{VIFs: []simulator.VIF{{MAC: vifs[0].MAC, Network: prod.Object}}}) // runs
	params := map[string]string{"network_recovery_uuid": recovery.UUID, "network_mapping": "mapped=" + other.UUID, "start_vm": "true"}

	require.NoError(t, spawnVM(context.Background(), t, sim, files, params))

	require.Len(t, sim.Record(recovery.Ref)["VIFs"], 3)
	require.Empty(t, sim.Record(other.Ref)["VIFs"])
	require.Equal(t, []any{original.VIFs[0].Ref}, sim.Record(prod.Ref)["VIFs"])
}

func TestSpawnPrefersTheOriginalNetwork(t *testing.T) {
	files := backup(t, nil)
	sim, _ := drPool(t)
	_, rest, _ := strings.Cut(files["/.nics.json"], `"network": {`)
	_, rest, _ = strings.Cut(rest, `"uuid": "`)
	uuid, _, _ := strings.Cut(rest, `"`)
	original := sim.AddNetwork(simulator.Network{NameLabel: "renamed", Record: map[string]any{"uuid": uuid}})

	require.NoError(t, spawnVM(context.Background(), t, sim, files, nil))

	require.Len(t, sim.Record(original.Ref)["VIFs"], 1)
}

func TestSpawnWithoutNICs(t *testing.T) {
	sim := simulator.New(t) // no network "prod"
	files := backup(t, nil)
	files["/nics.json"] = files["/.nics.json"] // where older backups have it
	delete(files, "/.nics.json")

	require.NoError(t, spawnVM(context.Background(), t, sim, files, map[string]string{"network_adapter_restore_mode": "remove"}))

	require.Empty(t, sim.Record(sim.Refs("VM")[0])["VIFs"])
}

// Whatever stands in the way is reported before a disk is written, all at
// once.
func TestSpawnChecksFirst(t *testing.T) {
	files := backup(t, nil)
	without := func(name string) map[string]string {
		out := maps.Clone(files)
		delete(out, name)
		return out
	}
	for name, tc := range map[string]struct {
		files   map[string]string
		setup   func(*simulator.Simulator)
		wantErr []string
	}{
		"missing network and sr, and a vtpm": {
			files: backup(t, map[string]any{"VTPMs": []string{"OpaqueRef:vtpm"}}),
			setup: func(sim *simulator.Simulator) {
				sim.Update(sim.Refs("pool")[0], map[string]any{"default_SR": simulator.NullRef})
			},
			wantErr: []string{"virtual TPM", `no network "prod"`, "network_mapping", "network_adapter_restore_mode=remove", "sr_uuid"},
		},
		"ambiguous network": {
			files: files,
			setup: func(sim *simulator.Simulator) {
				sim.AddNetwork(simulator.Network{NameLabel: "prod"})
				sim.AddNetwork(simulator.Network{NameLabel: "prod"})
			},
			wantErr: []string{`2 networks are named "prod"`},
		},
		"no nics":      {files: without("/.nics.json"), wantErr: []string{"/.nics.json", "network_adapter_restore_mode=remove"}},
		"no vm config": {files: without("/.vm-config.json"), wantErr: []string{"/.vm-config.json"}},
	} {
		t.Run(name, func(t *testing.T) {
			sim := simulator.New(t)
			if tc.setup != nil {
				tc.setup(sim)
			}
			err := spawnVM(context.Background(), t, sim, tc.files, nil)
			for _, want := range tc.wantErr {
				require.ErrorContains(t, err, want)
			}
			assert.Empty(t, sim.CallsTo("VDI.create"))
			requireNothingLeft(t, sim)
		})
	}
}

func TestSpawnRefusesAnIncompleteBackup(t *testing.T) {
	for name, tc := range map[string]struct {
		without []string
		wantErr string
	}{
		"one disk missing":            {[]string{"/block-storage/disk-1/"}, "disks 1 of the vm are not in the backup"},
		"every disk missing":          {[]string{"/block-storage/"}, "disks 0, 1 of the vm are not in the backup"},
		"older backup without a disk": {[]string{"/block-storage/", "/.disks.json"}, "no disks"},
	} {
		t.Run(name, func(t *testing.T) {
			sim, _ := drPool(t)
			files := backup(t, nil)
			maps.DeleteFunc(files, func(file, _ string) bool {
				return slices.ContainsFunc(tc.without, func(prefix string) bool { return strings.HasPrefix(file, prefix) })
			})

			err := spawnVM(context.Background(), t, sim, files, nil)

			require.ErrorContains(t, err, tc.wantErr)
			require.Empty(t, sim.CallsTo("VM.create"))
			requireNothingLeft(t, sim)
		})
	}
}

func TestSpawnFromABackupWithoutADiskList(t *testing.T) {
	sim, _ := drPool(t)
	files := backup(t, nil)
	delete(files, "/.disks.json")

	require.NoError(t, spawnVM(context.Background(), t, sim, files, nil))

	require.Len(t, sim.Refs("VDI"), 2)
}

func TestSpawnAVMWithoutDisks(t *testing.T) {
	source := simulator.New(t)
	imp := newImporter(t, source, source.AddVM(simulator.VM{}).UUID)
	files, err := runImport(imp)
	require.NoError(t, err)
	require.NoError(t, imp.Close(context.Background()))
	sim, _ := drPool(t)

	require.NoError(t, spawnVM(context.Background(), t, sim, files, nil))

	require.Len(t, sim.Refs("VM"), 1)
}

func TestSpawnLeavesNothingBehindOnError(t *testing.T) {
	files := backup(t, nil)
	with := func(name, contents string) map[string]string {
		out := maps.Clone(files)
		out[name] = contents
		return out
	}
	noContents := maps.Clone(files)
	delete(noContents, dataFile)

	for name, tc := range map[string]struct {
		files   map[string]string
		fail    string // the call that fails
		wantErr string
	}{
		"disk cut short":        {files: with(dataFile, "da"), wantErr: dataFile},
		"disk without contents": {files: noContents, wantErr: "disk 1 has no contents"},
		"unknown file":          {files: with("/block-storage/disk-1/disk.vhd", ""), wantErr: "not part of a vm backup"},
		"vm":                    {files: files, fail: "VM.create"},
		"bios strings":          {files: files, fail: "VM.set_bios_strings"},
		"vbd":                   {files: files, fail: "VBD.create"},
		"vif":                   {files: files, fail: "VIF.create"},
	} {
		t.Run(name, func(t *testing.T) {
			sim, _ := drPool(t)
			if tc.fail != "" {
				sim.Fail(tc.fail, simulator.Always, "INTERNAL_ERROR", "boom")
				tc.wantErr = "boom"
			}
			err := spawnVM(context.Background(), t, sim, tc.files, nil)
			require.ErrorContains(t, err, tc.wantErr)
			requireNothingLeft(t, sim)
		})
	}
}

func TestSpawnCleansUpWhenCancelled(t *testing.T) {
	sim, _ := drPool(t)
	ctx, cancel := context.WithCancel(context.Background())
	sim.Intercept("VBD.create", func(params []any, next simulator.Handler) (any, error) {
		cancel()
		return next(params)
	})

	err := spawnVM(ctx, t, sim, backup(t, nil), nil)

	require.ErrorIs(t, err, context.Canceled)
	requireNothingLeft(t, sim)
}

// slowClose is a disk that takes until the end of the test to close, as the
// SDK does for one that was not read to its end.
type slowClose struct {
	io.Reader
	closed <-chan struct{}
}

func (r slowClose) Close() error {
	<-r.closed
	return nil
}

func TestSpawnFailsWithoutReadingTheRestOfTheDisk(t *testing.T) {
	sim := simulator.New(t)
	exp := newExporter(t, sim, "spawn")
	closed := make(chan struct{})
	defer close(closed)
	records := make(chan *integration.Record, 2)
	records <- &integration.Record{Pathname: "/block-storage/disk-0/.METADATA.json", Reader: io.NopCloser(strings.NewReader("{}"))}
	records <- &integration.Record{Pathname: diskFile, Reader: slowClose{strings.NewReader("disk"), closed}}
	done := make(chan error, 1)

	go func() { done <- exp.Export(context.Background(), nil, records, make(chan *integration.Result, 2)) }()

	select {
	case err := <-done:
		require.ErrorContains(t, err, "/.vm-config.json")
	case <-time.After(5 * time.Second):
		t.Fatal("the export waits for the disk to close")
	}
}

func TestSpawnStopsWhenNobodyReadsTheResults(t *testing.T) {
	sim, _ := drPool(t)
	exp := newExporter(t, sim, "spawn")
	files := backup(t, nil)
	for name, record := range map[string]*integration.Record{
		"success": {Pathname: "/.vm-config.json", Reader: io.NopCloser(strings.NewReader(files["/.vm-config.json"]))},
		"error":   {Pathname: "/unknown", Reader: io.NopCloser(strings.NewReader(""))},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			records := make(chan *integration.Record)
			results := make(chan *integration.Result)
			done := make(chan error, 1)
			go func() { done <- exp.Export(ctx, nil, records, results) }()
			records <- record

			cancel()

			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(5 * time.Second):
				<-results // let it end, or closing the exporter hangs too
				t.Fatal("the export waits for its results to be read")
			}
		})
	}
}

// Plakar closes a cancelled exporter without waiting for Export.
func TestCloseLetsTheSpawnCleanUp(t *testing.T) {
	sim, _ := drPool(t)
	exp, err := instance.NewExporter(context.Background(), &integration.Options{}, "xcp-ng-instance", params(sim, "spawn", simulator.Password))
	require.NoError(t, err)
	files := backup(t, nil)
	disk, contents := io.Pipe()
	records := make(chan *integration.Record, 4)
	for _, name := range []string{"/.vm-config.json", "/.nics.json", "/block-storage/disk-0/.METADATA.json"} {
		records <- &integration.Record{Pathname: name, Reader: io.NopCloser(strings.NewReader(files[name]))}
	}
	records <- &integration.Record{Pathname: diskFile, Reader: disk}
	done := make(chan error, 1)
	go func() { done <- exp.Export(context.Background(), nil, records, make(chan *integration.Result, 4)) }()
	_, err = io.WriteString(contents, "raw") // returns once the upload reads it
	require.NoError(t, err)
	require.NotEmpty(t, sim.Refs("VDI"))
	time.AfterFunc(50*time.Millisecond, func() { _ = contents.CloseWithError(io.ErrUnexpectedEOF) })

	require.NoError(t, exp.Close(context.Background()))

	require.Error(t, <-done)
	requireNothingLeft(t, sim)
}

func TestSpawnReportsWhatItCouldNotCleanUp(t *testing.T) {
	sim, _ := drPool(t)
	sim.Fail("VM.create", 1, "INTERNAL_ERROR", "boom")
	sim.Fail("VDI.destroy", simulator.Always, "VDI_IN_USE", "OpaqueRef:x", "destroy")

	err := spawnVM(context.Background(), t, sim, backup(t, nil), nil)

	require.ErrorContains(t, err, "boom")
	require.ErrorContains(t, err, "remove by hand")
}

func TestSpawnPing(t *testing.T) {
	sim := simulator.New(t)
	require.NoError(t, newExporter(t, sim, "spawn").Ping(context.Background()))
}
