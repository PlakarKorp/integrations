package binimporter

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFastCheckpointOption(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "unset", value: ""},
		{name: "true", value: "true"},
		{name: "false", value: "false"},
		{name: "invalid", value: "sometimes", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]string{"location": "postgres+bin://localhost"}
			if tt.value != "" {
				config["fast_checkpoint"] = tt.value
			}
			imp, err := NewBinImporter(context.Background(), nil, "postgres+bin", config)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NoError(t, imp.Close(context.Background()))
		})
	}
}
