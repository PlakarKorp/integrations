package k8s

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/k8s/tee"
	"sigs.k8s.io/yaml"
)

// volumeRestore restores the data of a PVC, one record at a time.
type volumeRestore struct {
	exp *tee.Exporter

	// stripped from the data records
	prefix string
}

// startVolume creates in ns the PVC described by the config.yaml record,
// then starts restoring its data from the records under prefix.
func (k *k8s) startVolume(ctx context.Context, record *integration.Record, ns, prefix string) (*volumeRestore, error) {
	b, err := io.ReadAll(record.Reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read %q: %w", record.Pathname, err)
	}

	pvc, err := pvcfrom(b)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %q as pvc: %w", record.Pathname, err)
	}

	// apply() is going to remap the manifest anyway, keep track of
	// the right namespace.
	pvc.Namespace = ns

	b, err = yaml.Marshal(pvc)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal %q as pvc: %w", record.Pathname, err)
	}

	if err := k.apply(ctx, record.Pathname, bytes.NewReader(b)); err != nil {
		return nil, fmt.Errorf("failed to apply pvc %q: %w", record.Pathname, err)
	}

	exp, err := k.exporterfor(ctx, pvc)
	if err != nil {
		return nil, fmt.Errorf("failed to restore pvc %q: %w", record.Pathname, err)
	}

	return &volumeRestore{exp: tee.New(ctx, exp), prefix: prefix}, nil
}

// push restores record, which must be under the prefix, and returns its
// result.  The error is set if the exporter failed and can't take more.
func (v *volumeRestore) push(record *integration.Record) (*integration.Result, error) {
	pathname := strings.TrimPrefix(record.Pathname, v.prefix)
	newrecord := *record
	newrecord.Pathname = pathname
	newrecord.FileInfo.Lname = path.Base(pathname)

	res, err := v.exp.Push(&newrecord)
	if err != nil {
		return record.Error(err), err
	}
	return &integration.Result{Record: *record, Err: res.Err}, res.Err
}

// wait closes the exporter and waits for it to be done.
func (v *volumeRestore) wait() error {
	return v.exp.Wait()
}
