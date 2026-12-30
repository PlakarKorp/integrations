/*
 * Copyright (c) 2025 Gilles Chehade <gilles@poolp.org>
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

package common

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/PlakarKorp/go-smb/client"
	"github.com/PlakarKorp/go-smb/smb2"
)

// SecurityAttr is the extended attribute NT ACLs are recorded under: the raw
// self-relative security descriptor, named as Linux's cifs client does.
const SecurityAttr = "system.cifs_ntsd"

// MaxSecurityDescriptor bounds a descriptor, as go-smb does when reading one.
const MaxSecurityDescriptor = 64 << 10

const (
	ownerInfo = smb2.OwnerSecurityInformation | smb2.GroupSecurityInformation
	daclInfo  = smb2.DACLSecurityInformation

	// Control bits of a security descriptor.
	daclAutoInheritReq = 0x0100
	daclAutoInherited  = 0x0400
)

// ErrOwnerNotSet reports that a descriptor was applied without its owner and
// group.
var ErrOwnerNotSet = errors.New("ACL restored without its owner and group")

// SecurityDescriptor returns the owner, group and DACL of p. The SACL is left
// out: reading it takes a privilege backup accounts rarely hold.
func (c *Conn) SecurityDescriptor(ctx context.Context, p string) ([]byte, error) {
	f, err := c.openSecurity(ctx, p, smb2.ReadControl)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.SecurityDescriptor(ctx, ownerInfo|daclInfo)
}

// IsUnsupported reports whether err means that the share has no security
// descriptors at all, as on a FAT volume.
func IsUnsupported(err error) bool {
	return errors.Is(err, smb2.StatusNotSupported) || errors.Is(err, smb2.StatusInvalidDeviceRequest)
}

// SetSecurityDescriptor applies the owner, group and DACL of sd to p. An
// account may be allowed to change the DACL but not to give the file away: the
// DACL is then applied alone and the error wraps ErrOwnerNotSet.
func (c *Conn) SetSecurityDescriptor(ctx context.Context, p string, sd []byte) error {
	sd, err := requestInherited(sd)
	if err != nil {
		return err
	}
	err = c.setSecurity(ctx, p, smb2.WriteDAC|smb2.WriteOwner, ownerInfo|daclInfo, sd)
	if err == nil {
		return nil
	}
	if derr := c.setSecurity(ctx, p, smb2.WriteDAC, daclInfo, sd); derr != nil {
		return derr
	}
	return fmt.Errorf("%w: %w", ErrOwnerNotSet, err)
}

func (c *Conn) setSecurity(ctx context.Context, p string, access, info uint32, sd []byte) error {
	f, err := c.openSecurity(ctx, p, access)
	if err != nil {
		return err
	}
	err = f.SetSecurityDescriptor(ctx, info, sd)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// openSecurity opens p for its descriptor only. The backup intent lets backup
// operators past the ACL itself.
func (c *Conn) openSecurity(ctx context.Context, p string, access uint32) (*client.File, error) {
	return c.Share.Create(ctx, SharePath(p), &client.OpenOptions{
		DesiredAccess:     access,
		CreateDisposition: smb2.FileOpen,
		ShareAccess:       smb2.FileShareRead | smb2.FileShareWrite | smb2.FileShareDelete,
		CreateOptions:     smb2.FileOpenReparsePoint | smb2.FileOpenForBackupIntent,
	})
}

// requestInherited returns sd ready to be set. A server drops the
// auto-inherited bit unless it comes with the matching request bit, and the
// DACL would then no longer follow changes made to its parent.
func requestInherited(sd []byte) ([]byte, error) {
	if len(sd) < 20 || len(sd) > MaxSecurityDescriptor {
		return nil, fmt.Errorf("invalid security descriptor: %d bytes", len(sd))
	}
	control := binary.LittleEndian.Uint16(sd[2:])
	if control&daclAutoInherited == 0 {
		return sd, nil
	}
	sd = append([]byte(nil), sd...)
	binary.LittleEndian.PutUint16(sd[2:], control|daclAutoInheritReq)
	return sd, nil
}
