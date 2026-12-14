// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"maps"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// Test helpers the System menu's tests share.

// sameSet reports whether a form set exactly want.
func sameSet(got, want map[string]string) bool { return maps.Equal(got, want) }

// importPlanSteps import name by id with config, then plan config, which
// must plan nothing. The configuration names the provider's source, which an
// import step, unlike the others, doesn't add.
func importPlanSteps(name, id, config string) []resource.TestStep {
	config = `
terraform {
  required_providers {
    cr1000 = { source = "registry.opentofu.org/regulad/cr1000" }
  }
}
` + config
	return []resource.TestStep{
		{Config: config, ResourceName: name, ImportState: true, ImportStateId: id, ImportStatePersist: true},
		{Config: config, PlanOnly: true},
	}
}

// adminRouter serves cgi_ui_admin.js as the CR1000B in the snapshot does,
// with a made-up domain and password hash.
func adminRouter() *fakerouter.Router {
	r := fakerouter.New()
	for key, v := range map[string]string{
		"auto_refresh_monitor":   "1",
		"http_maxFailTimes":      "10",
		"https_port":             "443",
		"https_remote_ipv4_port": "443",
		"https_remote_ipv6_port": "443",
		"old_domainName":         "",
		"security_logIP":         "",
		"security_logLevel":      "",
		"session_max":            "10",
		"session_timeout":        "600",
		"sys_domainName":         "home.example",
		"sys_hostName":           "CR1000B",
		"sys_lannopwd":           "0",
		"sys_location":           "Other",
		"sys_logEnable":          "1",
		"sys_logIP":              "",
		"sys_logLevel":           "",
		"user_fullName":          "Administrator",
		"user_userPass":          client.AdminPasswordHash("made-up-old-password"),
		"wan_dhcp_timeout":       "90",
		"warn_before_save":       "1",
	} {
		r.Set(uiAdminPage, key, v)
	}
	return r
}

// systemActions are the page's six actions, the last for a new password.
var systemActions = []string{
	"dnsmasq_restart", "ui_firewall", "syslog_ng_refresh_restart", "ui_lan", "ui_reload_owl_config", "ui_system_res",
}

// checkChain checks that the forms from first on are the page's chain of six,
// each setting want, and the last also the password's hash when one is
// given.
func checkChain(t *testing.T, r *fakerouter.Router, first int, want map[string]string, password string) {
	t.Helper()
	defer r.Lock()()
	forms := r.Forms[first:]
	if len(forms) != 6 {
		t.Fatalf("the save sent %d forms, not 6: %+v", len(forms), forms)
	}
	for i, f := range forms {
		action, set := systemActions[i], want
		if i == 5 {
			if password == "" {
				action = "ui_system_p"
			} else {
				set = maps.Clone(want)
				set["user_userPass"] = client.AdminPasswordHash(password)
			}
		}
		if f.Action != action || f.Params != "" {
			t.Errorf("form %d sent action %q, params %q; want %q", i, f.Action, f.Params, action)
		}
		if !sameSet(f.Set, set) {
			t.Errorf("form %d set %d keys (%v present), not the %d wanted", i, len(f.Set), keysOf(f.Set), len(set))
		}
	}
}

// keysOf lists a form's keys without its values, which may be secrets.
func keysOf(set map[string]string) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	return keys
}

func TestSystemResource(t *testing.T) {
	r := adminRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_system" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_system.this", "host_name", "CR1000B"),
					resource.TestCheckResourceAttr("cr1000_system.this", "concurrent_sessions", "10"),
					resource.TestCheckResourceAttr("cr1000_system.this", "session_lifetime_seconds", "600"),
					resource.TestCheckResourceAttr("cr1000_system.this", "lan_password_prompt", "true"),
					resource.TestCheckResourceAttr("cr1000_system.this", "remote_system_log_level", "none"),
					resource.TestCheckResourceAttr("cr1000_system.this", "remote_system_log_host", ""),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// A change, with a new password, is the page's chain of six;
				// only the sixth carries the password, hashed. session_max,
				// unset, isn't touched.
				Config: fakeConfig + `resource "cr1000_system" "this" {
  host_name                 = "router"
  domain_name               = "lan.example"
  remote_system_log_level   = "warning"
  remote_system_log_host    = "10.0.0.5"
  admin_password_wo         = "made-up-new-password"
  admin_password_wo_version = 1
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_system.this", "host_name", "router"),
					resource.TestCheckResourceAttr("cr1000_system.this", "concurrent_sessions", "10"),
					resource.TestCheckNoResourceAttr("cr1000_system.this", "admin_password_wo"),
					func(*tfstate.State) error {
						checkChain(t, r, 0, map[string]string{
							"sys_hostName":   "router",
							"sys_domainName": "lan.example",
							"old_domainName": "home.example",
							"sys_logLevel":   "warn",
							"sys_logIP":      "10.0.0.5",
						}, "made-up-new-password")
						if r.Get(uiAdminPage, "user_userPass") != client.AdminPasswordHash("made-up-new-password") {
							t.Error("user_userPass isn't the new password's hash")
						}
						return nil
					},
				),
			},
			{
				// Without a new version, the password isn't written; the
				// last request is ui_system_p.
				Config: fakeConfig + `resource "cr1000_system" "this" {
  host_name                 = "router"
  domain_name               = "lan.example"
  remote_system_log_level   = "warning"
  remote_system_log_host    = "10.0.0.5"
  session_lifetime_seconds  = 900
  https_port                = 8443
  admin_password_wo         = "made-up-other-password"
  admin_password_wo_version = 1
}`,
				Check: func(*tfstate.State) error {
					// The page clears old_domainName with every save that
					// keeps the domain; the fake router kept the last one.
					checkChain(t, r, 6, map[string]string{
						"old_domainName":         "",
						"session_timeout":        "900",
						"https_port":             "8443",
						"https_remote_ipv4_port": "8443",
						"https_remote_ipv6_port": "8443",
					}, "")
					return nil
				},
			},
			{
				// An unchanged password, with a new version, sends nothing.
				Config: fakeConfig + `resource "cr1000_system" "this" {
  host_name                 = "router"
  domain_name               = "lan.example"
  remote_system_log_level   = "warning"
  remote_system_log_host    = "10.0.0.5"
  session_lifetime_seconds  = 900
  https_port                = 8443
  admin_password_wo         = "made-up-new-password"
  admin_password_wo_version = 2
}`,
				Check: func(*tfstate.State) error {
					if n := formCount(r); n != 12 {
						t.Errorf("rewriting the same password sent %d forms in all, not 12", n)
					}
					return nil
				},
			},
			{
				ResourceName:            "cr1000_system.this",
				ImportState:             true,
				ImportStateId:           "cr1000",
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"admin_password_wo_version"},
			},
		},
	})
}

// The page's checks of the remote log host.
func TestSystemLogHostChecks(t *testing.T) {
	r := adminRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_system" "this" {
  remote_security_log_level = "error"
  remote_security_log_host  = ""
}`,
				ExpectError: regexp.MustCompile(`requires a host`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_system" "this" { remote_security_log_level = "error" }`,
				ExpectError: regexp.MustCompile(`needs an IPv4 address`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_system" "this" { remote_system_log_host = "10.0.0.9" }`,
				ExpectError: regexp.MustCompile(`only with a level`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_system" "this" { remote_system_log_host = "0.0.0.0" }`,
				ExpectError: regexp.MustCompile(`must be an IPv4 address|0\.0\.0\.0`),
			},
		},
	})
	if n := formCount(r); n != 0 {
		t.Errorf("refused changes sent %d forms", n)
	}
}

// Importing the snapshot's settings with them written out plans nothing; in
// particular, it leaves session_max at 10 and session_timeout at 600.
func TestSystemImportSnapshot(t *testing.T) {
	r := adminRouter()
	config := fakeConfig + `resource "cr1000_system" "this" {
  host_name                   = "CR1000B"
  domain_name                 = "home.example"
  location                    = "Other"
  unsuccessful_login_attempts = 10
  auto_refresh                = true
  lan_password_prompt         = true
  warn_before_changes         = true
  session_lifetime_seconds    = 600
  concurrent_sessions         = 10
  https_port                  = 443
  system_logging              = true
  remote_system_log_level     = "none"
  remote_system_log_host      = ""
  remote_security_log_level   = "none"
  remote_security_log_host    = ""
  dhcp_timeout_seconds        = 90
}`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps:                    importPlanSteps("cr1000_system.this", "cr1000", config),
	})
	if n := formCount(r); n != 0 {
		t.Errorf("importing sent %d forms", n)
	}
}
