package integration

import (
	"io/fs"
	"testing"

	"github.com/PlakarKorp/integrations/smb/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func connect(t *testing.T, addr string) *common.Conn {
	t.Helper()
	cfg, err := common.ParseConfig(map[string]string{
		"location": "smb://" + addr + "/" + share,
		"username": username,
		"password": password,
	})
	require.NoError(t, err)
	conn, err := common.Connect(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
	return conn
}

func TestConnRenameMovesFile(t *testing.T) {
	conn := connect(t, server(t))
	dir := testDir(t)
	sh(t, "printf old > "+shareDir+dir+"/src")

	require.NoError(t, conn.Rename(t.Context(), dir+"/src", dir+"/dst"))

	assert.False(t, exists(t, dir+"/src"))
	assert.Equal(t, "old", sh(t, "cat "+shareDir+dir+"/dst"))
}

func TestConnRenameKeepsExistingTarget(t *testing.T) {
	conn := connect(t, server(t))
	dir := testDir(t)
	sh(t, "printf new > "+shareDir+dir+"/src && printf kept > "+shareDir+dir+"/dst")

	err := conn.Rename(t.Context(), dir+"/src", dir+"/dst")
	require.ErrorIs(t, err, fs.ErrExist)

	assert.Equal(t, "new", sh(t, "cat "+shareDir+dir+"/src"))
	assert.Equal(t, "kept", sh(t, "cat "+shareDir+dir+"/dst"))
}

func TestConnRenameMissingSource(t *testing.T) {
	conn := connect(t, server(t))
	dir := testDir(t)

	err := conn.Rename(t.Context(), dir+"/src", dir+"/dst")
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.False(t, exists(t, dir+"/dst"))
}

func TestConnReplaceOverwritesTarget(t *testing.T) {
	conn := connect(t, server(t))
	dir := testDir(t)
	sh(t, "printf new > "+shareDir+dir+"/src && printf old > "+shareDir+dir+"/dst")

	require.NoError(t, conn.Replace(t.Context(), dir+"/src", dir+"/dst"))

	assert.False(t, exists(t, dir+"/src"))
	assert.Equal(t, "new", sh(t, "cat "+shareDir+dir+"/dst"))
}
