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
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/PlakarKorp/go-smb/krb"
	krb5client "github.com/jcmturner/gokrb5/v8/client"
	krb5config "github.com/jcmturner/gokrb5/v8/config"
	"github.com/jcmturner/gokrb5/v8/credentials"
	"github.com/jcmturner/gokrb5/v8/keytab"
)

const defaultKrb5Conf = "/etc/krb5.conf"

// Kerberos holds the settings specific to Kerberos authentication. The
// principal is the Config's User, its realm the Config's Domain.
type Kerberos struct {
	Conf   string // krb5.conf, $KRB5_CONFIG or /etc/krb5.conf if empty
	Keytab string
	CCache string // credential cache, $KRB5CCNAME if no other credential is given
	SPN    string // service principal, cifs/<host> if empty
}

// parseAuth reads the authentication settings of config into cfg, whose
// credentials are already set.
func parseAuth(cfg *Config, config map[string]string) error {
	switch auth := config["auth"]; auth {
	case "", "ntlm":
		for _, k := range []string{"krb5_conf", "keytab", "ccache", "spn"} {
			if config[k] != "" {
				return fmt.Errorf("parameter %s needs auth=kerberos", k)
			}
		}
		if cfg.User == "" {
			// SMB requires a principal; "Guest" is the conventional anonymous user.
			cfg.User = "Guest"
		}
		return nil
	case "kerberos":
	default:
		return fmt.Errorf("unknown auth %q: want ntlm or kerberos", auth)
	}

	k := &Kerberos{
		Conf:   config["krb5_conf"],
		Keytab: config["keytab"],
		CCache: config["ccache"],
		SPN:    config["spn"],
	}
	given := 0
	for _, s := range []string{cfg.Password, k.Keytab, k.CCache} {
		if s != "" {
			given++
		}
	}
	if given > 1 {
		return errors.New("password, keytab and ccache are mutually exclusive")
	}
	if cfg.User == "" && (cfg.Password != "" || k.Keytab != "") {
		return errors.New("kerberos with a password or a keytab needs a username")
	}
	cfg.Kerberos = k
	return nil
}

// login obtains the Kerberos credentials of cfg. The caller must Destroy the
// returned client.
func login(cfg *Config) (*krb5client.Client, error) {
	k := cfg.Kerberos

	conf := k.Conf
	if conf == "" {
		conf = os.Getenv("KRB5_CONFIG")
	}
	if conf == "" {
		conf = defaultKrb5Conf
	}
	krb5conf, err := krb5config.Load(conf)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", conf, err)
	}

	realm := cfg.Domain
	if realm == "" {
		realm = krb5conf.LibDefaults.DefaultRealm
	}

	// Active Directory does not answer FAST negotiation.
	noFAST := krb5client.DisablePAFXFAST(true)

	var cl *krb5client.Client
	switch {
	case cfg.Password != "":
		cl = krb5client.NewWithPassword(cfg.User, realm, cfg.Password, krb5conf, noFAST)
	case k.Keytab != "":
		kt, err := keytab.Load(k.Keytab)
		if err != nil {
			return nil, fmt.Errorf("load keytab %s: %w", k.Keytab, err)
		}
		cl = krb5client.NewWithKeytab(cfg.User, realm, kt, krb5conf, noFAST)
	default:
		return loginCCache(cfg, krb5conf, noFAST)
	}
	if err := cl.Login(); err != nil {
		cl.Destroy()
		return nil, fmt.Errorf("login as %s@%s: %w", cfg.User, realm, err)
	}
	return cl, nil
}

func loginCCache(cfg *Config, krb5conf *krb5config.Config, settings ...func(*krb5client.Settings)) (*krb5client.Client, error) {
	name := cfg.Kerberos.CCache
	if name == "" {
		name = os.Getenv("KRB5CCNAME")
	}
	if name == "" {
		return nil, errors.New("no credential: set password, keytab, ccache or $KRB5CCNAME")
	}
	cc, err := credentials.LoadCCache(strings.TrimPrefix(name, "FILE:"))
	if err != nil {
		return nil, fmt.Errorf("load credential cache %s: %w", name, err)
	}
	if user := cc.GetClientPrincipalName().PrincipalNameString(); cfg.User != "" && cfg.User != user {
		return nil, fmt.Errorf("credential cache %s belongs to %q, not %q", name, user, cfg.User)
	}
	cl, err := krb5client.NewFromCCache(cc, krb5conf, settings...)
	if err != nil {
		return nil, fmt.Errorf("credential cache %s: %w", name, err)
	}
	return cl, nil
}

func newKerberosAuth(cl *krb5client.Client, cfg *Config) *krb.Client {
	auth := krb.New(cl)
	auth.SPN = cfg.Kerberos.SPN
	return auth
}
