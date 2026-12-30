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
	"fmt"
	"os"
	"strings"

	"github.com/PlakarKorp/go-nfs/rpc"
	"github.com/PlakarKorp/go-nfs/rpc/gss"
	"github.com/go-krb5/krb5/client"
	"github.com/go-krb5/krb5/config"
	"github.com/go-krb5/krb5/keytab"
)

// protections are the RPCSEC_GSS services of the Kerberos flavors.
var protections = map[string]rpc.RpcGssServiceT{
	"krb5":  rpc.RpcGssSvcNone,
	"krb5i": rpc.RpcGssSvcIntegrity,
	"krb5p": rpc.RpcGssSvcPrivacy,
}

// parseSecurity fills the Kerberos settings of cfg.
func parseSecurity(cfg *Config, config map[string]string) error {
	cfg.Sec = config["sec"]
	cfg.Principal = config["principal"]
	cfg.Keytab = config["keytab"]
	cfg.Krb5Conf = config["krb5_conf"]
	cfg.ServicePrincipal = config["service_principal"]

	switch _, krb5 := protections[cfg.Sec]; {
	case krb5:
		if cfg.Principal == "" || cfg.Keytab == "" {
			return fmt.Errorf("sec=%s needs a principal and a keytab", cfg.Sec)
		}
	case cfg.Sec == "" || cfg.Sec == "sys":
		cfg.Sec = "sys"
		// Going on without Kerberos is not what was asked for.
		for _, key := range []string{"principal", "keytab", "krb5_conf", "service_principal"} {
			if config[key] != "" {
				return fmt.Errorf("%s needs sec to be krb5, krb5i or krb5p", key)
			}
		}
	default:
		return fmt.Errorf("invalid sec %q: want sys, krb5, krb5i or krb5p", cfg.Sec)
	}

	if cfg.Krb5Conf == "" {
		cfg.Krb5Conf = os.Getenv("KRB5_CONFIG")
	}
	if cfg.Krb5Conf == "" {
		cfg.Krb5Conf = "/etc/krb5.conf"
	}
	if cfg.ServicePrincipal == "" {
		cfg.ServicePrincipal = "nfs/" + cfg.Host
	}
	return nil
}

// krb5Auth logs in and returns the authentication of the calls to version
// vers of program prog.
func (c *Config) krb5Auth(prog, vers uint32) (rpc.ClientAuth, error) {
	conf, err := config.Load(c.Krb5Conf)
	if err != nil {
		return nil, fmt.Errorf("krb5 configuration %s: %w", c.Krb5Conf, err)
	}
	kt, err := keytab.Load(c.Keytab)
	if err != nil {
		return nil, fmt.Errorf("keytab %s: %w", c.Keytab, err)
	}
	user, realm, ok := strings.Cut(c.Principal, "@")
	if !ok {
		realm = conf.LibDefaults.DefaultRealm
	}
	// Active Directory does not do FAST the way the library asks for it.
	cl := client.NewWithKeytab(user, realm, kt, conf, client.DisablePAFXFAST(true))
	if err := cl.Login(); err != nil {
		return nil, fmt.Errorf("kerberos login as %s: %w", c.Principal, err)
	}
	return gss.NewClientAuth(gss.ClientConfig{
		Krb5: cl, Service: c.ServicePrincipal, Protection: protections[c.Sec],
		Prog: prog, Vers: vers,
	})
}
