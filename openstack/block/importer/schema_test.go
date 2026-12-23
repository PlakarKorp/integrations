/*
 * Copyright (c) 2026 Peeyush Aggarwal <peeyushaggarwal94@gmail.com>
 *
 * Permission to use, copy, modify, and distribute this software for any
 * purpose with or without fee is hereby granted, provided that the above
 * copyright notice and this permission notice appear in all copies.
 *
 * THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES
 * WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF
 * MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR
 * ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES
 * WHATSOEVER RESULTING FROM LOSS OF USE, DATA OR PROFITS, WHETHER IN AN
 * ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF
 * OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.
 */

package importer

import (
	"bytes"
	"maps"
	"testing"

	"github.com/PlakarKorp/integrations/openstack/block"
	"github.com/PlakarKorp/integrations/openstack/common/keystonetest"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImporterSchemaAccepts(t *testing.T) {
	cloud := keystonetest.NewCloud(t, "vol-1")
	schema := compileSchema(t)

	tests := []struct {
		name string
		edit map[string]string
		drop []string
	}{
		{name: "volume"},
		{
			name: "password with trust",
			edit: map[string]string{"openstack_username": "trustee", "openstack_password": "pass", "openstack_trust_id": "t1"},
			drop: []string{"openstack_application_credential_id", "openstack_application_credential_secret"},
		},
		{name: "temporary metadata", edit: map[string]string{"openstack_temporary_metadata": "billing=exempt"}},
		{name: "temporary metadata, empty value", edit: map[string]string{"openstack_temporary_metadata": "billing="}},
		{name: "temporary metadata, = in value", edit: map[string]string{"openstack_temporary_metadata": "billing=a=b"}},
		{name: "transfer auto", edit: map[string]string{"openstack_transfer": "auto"}},
		{name: "transfer attach", edit: map[string]string{"openstack_transfer": "attach"}},
		{name: "transfer glance", edit: map[string]string{"openstack_transfer": "glance"}},
		{name: "snapshot", edit: map[string]string{"openstack_snapshot": "true"}},
		{name: "snapshot with transfer glance", edit: map[string]string{"openstack_snapshot": "true", "openstack_transfer": "glance"}},
		{name: "in place with transfer attach", edit: map[string]string{"openstack_snapshot": "false", "openstack_transfer": "attach"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := editedParams(cloud.AuthURL, "openstack-block://vol-1", tt.edit, tt.drop)

			require.NoError(t, schema.Validate(instance(p)))

			// NewImporter must agree, so the schema accepts what would work at startup.
			_, err := NewImporter(t.Context(), nil, block.Protocol, p)
			assert.NoError(t, err)
		})
	}
}

func TestImporterSchemaRejects(t *testing.T) {
	cloud := keystonetest.NewCloud(t, "vol-1")
	schema := compileSchema(t)

	tests := []struct {
		name string
		edit map[string]string
		drop []string
	}{
		{name: "no location", drop: []string{"location"}},
		{name: "location with a slash", edit: map[string]string{"location": "openstack-block://vol-1/x"}},
		{name: "location is the spawn placeholder", edit: map[string]string{"location": "openstack-block://spawn"}},
		{name: "no region", drop: []string{"openstack_region"}},
		{name: "blank region", edit: map[string]string{"openstack_region": " "}},
		{name: "two regions", edit: map[string]string{"openstack_region": "RegionOne,RegionTwo"}},
		{name: "unknown transfer", edit: map[string]string{"openstack_transfer": "swift"}},
		{name: "upper-case transfer", edit: map[string]string{"openstack_transfer": "Attach"}},
		{name: "in place with default transfer", edit: map[string]string{"openstack_snapshot": "false"}},
		{name: "in place with transfer auto", edit: map[string]string{"openstack_snapshot": "false", "openstack_transfer": "auto"}},
		{name: "in place with transfer glance", edit: map[string]string{"openstack_snapshot": "false", "openstack_transfer": "glance"}},
		{name: "snapshot not a boolean", edit: map[string]string{"openstack_snapshot": "no"}},
		{name: "upper-case snapshot", edit: map[string]string{"openstack_snapshot": "False"}},
		{name: "empty credential secret", edit: map[string]string{"openstack_application_credential_secret": ""}},
		{name: "temporary metadata, no =", edit: map[string]string{"openstack_temporary_metadata": "billing"}},
		{name: "temporary metadata, no key", edit: map[string]string{"openstack_temporary_metadata": "=exempt"}},
		{
			name: "trust with project id",
			edit: map[string]string{"openstack_username": "trustee", "openstack_password": "pass", "openstack_trust_id": "t1", "openstack_project_id": "p1"},
			drop: []string{"openstack_application_credential_id", "openstack_application_credential_secret"},
		},
		{
			name: "password with an empty project id",
			edit: map[string]string{"openstack_username": "user", "openstack_password": "pass", "openstack_project_id": ""},
			drop: []string{"openstack_application_credential_id", "openstack_application_credential_secret"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := editedParams(cloud.AuthURL, "openstack-block://vol-1", tt.edit, tt.drop)

			require.Error(t, schema.Validate(instance(p)))

			// NewImporter must agree, so the schema rejects what would fail at startup.
			_, err := NewImporter(t.Context(), nil, block.Protocol, p)
			assert.Error(t, err)
		})
	}
}

// editedParams is valid params with edit applied and drop deleted.
func editedParams(authURL, location string, edit map[string]string, drop []string) map[string]string {
	p := params(authURL, location)
	maps.Copy(p, edit)
	for _, k := range drop {
		delete(p, k)
	}
	return p
}

func TestImporterSchemaRejectsUnknownSettings(t *testing.T) {
	p := params("http://keystone/v3/", "openstack-block://vol-1")
	p["openstack_page_size"] = "10"
	assert.Error(t, compileSchema(t).Validate(instance(p)))
}

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(ImporterSchema))
	require.NoError(t, err)

	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource("schema.json", doc))
	schema, err := c.Compile("schema.json")
	require.NoError(t, err)
	return schema
}

func instance(params map[string]string) map[string]any {
	out := make(map[string]any, len(params))
	for k, v := range params {
		out[k] = v
	}
	return out
}
