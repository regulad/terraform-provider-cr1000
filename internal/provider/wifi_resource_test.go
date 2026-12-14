// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"strconv"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// wifiPrimaryRouter is a fake router whose Primary Network page holds what
// the CR1000B's snapshot does: SON on, every band on with one name,
// wpa2wpa3 on 2.4 and 5 GHz and wpa3 on 6 GHz. The passphrases and group key
// settings, which the snapshot redacts, are made up.
func wifiPrimaryRouter() *fakerouter.Router {
	r := fakerouter.New()
	set := func(k, v string) { r.Set(wifiPrimaryPage, k, v) }
	set("mesh_enable", "1")
	set("triband_mode", "2")
	set("iot_enable", "0")
	set("guest_enable", "0")
	set("wl_fronthaul6G", "1")
	for _, b := range wifiBands {
		set(b.key("Wireless_enable"), "1")
		set(b.key("wl_enable"), "1")
		set(b.key("wl_ssid"), "WahleNet")
		set(b.key("sharedkey"), "made-up-passphrase")
		set(b.key("broadcast_enable"), "0")
		set(b.key("groupkey_enable"), "1")
		set(b.key("groupkey_time"), "3600")
		set(b.key("qos_enable"), "1")
		set(b.key("qos_powersave"), "on")
		set(b.key("security_type"), "wpa2wpa3")
		set("enable_mac"+b.suffix+"0", "0")
		set("wl_macmode"+b.suffix+"0", "deny")
		for n := range wifiMACSlots {
			set("mac_lst"+b.suffix+"_0_"+strconv.Itoa(n), "")
		}
	}
	set("security_type6G", "wpa3")
	set("Wireless_mode24G", "bgnhe")
	set("Wireless_mode24G_he", "1")
	set("Wireless_mode24G_turboqam", "1")
	set("Wireless_mode5G_H", "anvhe")
	set("Wireless_mode5G_H_he", "1")
	set("Wireless_mode5G_H_turboqam", "1")
	set("Wireless_mode6G", "he")
	set("Wireless_mode6G_he", "1")
	set("Wireless_mode6G_turboqam", "1")
	r.ROD[wifiPrimaryPage] = map[string]any{"wifi_bh": "", "wifi_security_type_backup": ""}
	return r
}

// wifiBandConfig is a band as the snapshot holds it, written out, with
// set's attributes in place of the snapshot's.
func wifiBandConfig(security string, set map[string]string) string {
	attrs := map[string]string{
		"enabled":            "true",
		"ssid":               `"WahleNet"`,
		"security":           `"` + security + `"`,
		"broadcast":          "true",
		"group_key_enabled":  "true",
		"group_key_interval": "3600",
		"wmm":                "true",
		"wmm_power_save":     "true",
		"mac_authentication": `{ enabled = false, mode = "deny", addresses = [] }`,
	}
	for k, v := range set {
		attrs[k] = v
	}
	out := "{\n"
	for _, k := range sortedNames(attrs) {
		out += "    " + k + " = " + attrs[k] + "\n"
	}
	return out + "  }"
}

// wifiConfig is the snapshot's configuration written out, with the bands'
// attributes set changes and more lines.
func wifiConfig(set24, set5, set6 map[string]string, more string) string {
	return fakeConfig + `resource "cr1000_wifi" "this" {
  son_enabled = true
  band_24ghz  = ` + wifiBandConfig("wpa2wpa3", set24) + `
  band_5ghz   = ` + wifiBandConfig("wpa2wpa3", set5) + `
  band_6ghz   = ` + wifiBandConfig("wpa3", set6) + `
  ` + more + `
}`
}

// wifiFormsSince returns the forms the fake router took after the first n.
func wifiFormsSince(r *fakerouter.Router, n int) []fakerouter.Form {
	defer r.Lock()()
	return append([]fakerouter.Form(nil), r.Forms[n:]...)
}

// wifiCheckForm reports a form whose action, params or keys aren't the ones
// wanted; want maps each key the form must set to its value.
func wifiCheckForm(t *testing.T, f fakerouter.Form, action, params string, want map[string]string) {
	t.Helper()
	if f.Action != action || f.Params != params {
		t.Errorf("the form sent action %q, params %q; want %q, %q", f.Action, f.Params, action, params)
	}
	for k, v := range want {
		if got, ok := f.Set[k]; !ok || got != v {
			t.Errorf("the form set %s to %q (sent: %v); want %q", k, got, ok, v)
		}
	}
	for k := range f.Set {
		if _, ok := want[k]; !ok {
			t.Errorf("the form set %s too", k)
		}
	}
}

func TestWifiResource(t *testing.T) {
	r := wifiPrimaryRouter()
	var mark int
	renamed := map[string]string{"ssid": `"Renamed"`}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_wifi" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi.this", "son_enabled", "true"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_24ghz.ssid", "WahleNet"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_5ghz.security", "wpa2wpa3"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_6ghz.security", "wpa3"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_6ghz.broadcast", "true"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_24ghz.wmm_power_save", "true"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_24ghz.mac_authentication.mode", "deny"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_24ghz.mac_authentication.addresses.#", "0"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// The snapshot's configuration written out plans nothing.
				Config: wifiConfig(nil, nil, nil, ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				// With SON on, the bands' names must be alike.
				Config:      wifiConfig(map[string]string{"ssid": `"Split"`}, nil, nil, ""),
				ExpectError: regexp.MustCompile(`SON writes one network to every band`),
			},
			{
				// A new name and passphrase on every band: one save, with
				// every band's bit.
				PreConfig: func() { mark = formCount(r) },
				Config: wifiConfig(renamed, renamed, renamed, `passphrase_24ghz_wo = "another-passphrase"
  passphrase_24ghz_wo_version = 1`),
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_6ghz.ssid", "Renamed"),
					resource.TestCheckNoResourceAttr("cr1000_wifi.this", "passphrase_24ghz_wo"),
					func(*tfstate.State) error {
						forms := wifiFormsSince(r, mark)
						if len(forms) != 1 {
							t.Fatalf("the change sent %d forms", len(forms))
						}
						wifiCheckForm(t, forms[0], "ui_wireless_singleradio", "7", map[string]string{
							"wl_ssid24G": "Renamed", "wl_ssid5G_H": "Renamed", "wl_ssid6G": "Renamed",
							"sharedkey24G": "another-passphrase", "sharedkey5G_H": "another-passphrase", "sharedkey6G": "another-passphrase",
						})
						return nil
					},
				),
			},
			{
				// A band's own setting: that band's bit.
				PreConfig: func() { mark = formCount(r) },
				Config: wifiConfig(renamed, renamed, map[string]string{"ssid": `"Renamed"`, "group_key_interval": "7200"},
					`passphrase_24ghz_wo = "another-passphrase"
  passphrase_24ghz_wo_version = 1`),
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_singleradio", "4", map[string]string{"groupkey_time6G": "7200"})
					return nil
				},
			},
			{
				// The MAC Authentication list, with SON on: the master list,
				// copied to every band.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  band_24ghz = { mac_authentication = { enabled = true, mode = "allow", addresses = ["AA:BB:CC:DD:EE:FF"] } }
  band_5ghz  = { mac_authentication = { enabled = true, mode = "allow", addresses = ["AA:BB:CC:DD:EE:FF"] } }
  band_6ghz  = { mac_authentication = { enabled = true, mode = "allow", addresses = ["AA:BB:CC:DD:EE:FF"] } }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					want := map[string]string{}
					for _, b := range wifiBands {
						want["enable_mac"+b.suffix+"0"] = "1"
						want["wl_macmode"+b.suffix+"0"] = "allow"
						want["mac_lst"+b.suffix+"_0_0"] = "AA:BB:CC:DD:EE:FF"
					}
					wifiCheckForm(t, forms[0], "ui_wireless_singleradio", "7", want)
					return nil
				},
			},
			{
				ResourceName:      "cr1000_wifi.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"passphrase_24ghz_wo_version", "passphrase_5ghz_wo_version", "passphrase_6ghz_wo_version",
				},
			},
		},
	})
}

// Turning SON off is its own request first, writing in place of wpa2wpa3
// the planned security, not the backup key the router lacks.
func TestWifiSONOff(t *testing.T) {
	r := wifiPrimaryRouter()
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// wpa2wpa3 doesn't serve with SON off.
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  son_enabled = false
}`,
				ExpectError: regexp.MustCompile(`band_24ghz.security: wpa2wpa3 serves only`),
			},
			{
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  son_enabled = false
  band_24ghz  = { security = "wpa2" }
  band_5ghz   = { security = "wpa3", ssid = "WahleNet-5" }
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi.this", "son_enabled", "false"),
					resource.TestCheckResourceAttr("cr1000_wifi.this", "band_5ghz.ssid", "WahleNet-5"),
					func(*tfstate.State) error {
						forms := wifiFormsSince(r, 0)
						if len(forms) != 2 {
							t.Fatalf("turning SON off sent %d forms", len(forms))
						}
						wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{
							"mesh_enable": "0", "security_type24G": "wpa2", "security_type5G_H": "wpa3",
						})
						wifiCheckForm(t, forms[1], "ui_wireless_singleradio", "2", map[string]string{"wl_ssid5G_H": "WahleNet-5"})
						return nil
					},
				),
			},
			{
				// With SON off, a band's name may differ.
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  son_enabled = false
  band_24ghz  = { security = "wpa2" }
  band_5ghz   = { security = "wpa3", ssid = "WahleNet-5" }
}`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
		},
	})
}

// Turning SON off alone is ui_wireless_singleradio with action_params 3;
// turning it on copies the 2.4 GHz network to the others, with
// ui_wireless_single, and turns the IoT network on with the 6 GHz network
// serving every device.
func TestWifiSONToggle(t *testing.T) {
	r := wifiPrimaryRouter()
	for _, b := range []wifiBand{wifiBand24, wifiBand5} {
		r.Set(wifiPrimaryPage, b.key("security_type"), "wpa3")
	}
	var mark int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_wifi" "this" { son_enabled = false }`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, 0)
					if len(forms) != 1 {
						t.Fatalf("turning SON off sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_singleradio", "3", map[string]string{"mesh_enable": "0"})
					return nil
				},
			},
			{
				PreConfig: func() {
					mark = formCount(r)
					r.Set(wifiPrimaryPage, "wl_ssid5G_H", "Other")
					r.Set(wifiPrimaryPage, "broadcast_enable6G", "1")
				},
				Config: fakeConfig + `resource "cr1000_wifi" "this" { son_enabled = false }`,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  son_enabled = true
  band_5ghz   = { ssid = "WahleNet" }
  band_6ghz   = { broadcast = true }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("turning SON on sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{
						"mesh_enable": "1", "wl_ssid5G_H": "WahleNet", "broadcast_enable6G": "0", "iot_enable": "1",
					})
					return nil
				},
			},
		},
	})
}

// Turning the 6 GHz network off with SON on takes wpa2wpa3 away; turning it
// on again with the 6 GHz radio on forces the 2.4 and 5 GHz modes and turns
// the IoT network on.
func TestWifi6GHzNetwork(t *testing.T) {
	r := wifiPrimaryRouter()
	var mark int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_wifi" "this" { band_6ghz = { enabled = false } }`,
				ExpectError: regexp.MustCompile(`wpa2wpa3 serves only`),
			},
			{
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  band_24ghz = { security = "wpa2" }
  band_5ghz  = { security = "wpa2" }
  band_6ghz  = { enabled = false }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, 0)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_singleradio", "7", map[string]string{
						"wl_enable6G": "0", "security_type24G": "wpa2", "security_type5G_H": "wpa2",
					})
					return nil
				},
			},
			{
				// wpa2 doesn't serve with the 6 GHz network on.
				PreConfig: func() {
					r.Set(wifiPrimaryPage, "Wireless_mode24G", "bgn")
					r.Set(wifiPrimaryPage, "Wireless_mode24G_he", "0")
					r.Set(wifiPrimaryPage, "Wireless_mode24G_turboqam", "0")
				},
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  band_24ghz = { security = "wpa2" }
  band_5ghz  = { security = "wpa2" }
  band_6ghz  = { enabled = true }
}`,
				ExpectError: regexp.MustCompile(`offers only wpa3 and wpa2wpa3`),
			},
			{
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  band_24ghz = { security = "wpa2wpa3" }
  band_5ghz  = { security = "wpa2wpa3" }
  band_6ghz  = { enabled = true }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{
						"wl_enable6G": "1", "security_type24G": "wpa2wpa3", "security_type5G_H": "wpa2wpa3",
						"Wireless_mode24G": "bgnhe", "Wireless_mode24G_he": "1", "Wireless_mode24G_turboqam": "1",
						"iot_enable": "1",
					})
					return nil
				},
			},
		},
	})
}

// A network can't be turned on, nor its settings changed, while its radio is
// off.
func TestWifiNeedsRadio(t *testing.T) {
	r := wifiPrimaryRouter()
	r.Set(wifiPrimaryPage, "mesh_enable", "0")
	for _, b := range wifiBands {
		r.Set(wifiPrimaryPage, b.key("security_type"), "wpa3")
	}
	r.Set(wifiPrimaryPage, "wl_enable5G_H", "0")
	r.Set(wifiPrimaryPage, "Wireless_enable5G_H", "0")
	r.Set(wifiPrimaryPage, "Wireless_enable6G", "0")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_wifi" "this" { band_5ghz = { enabled = true } }`,
				ExpectError: regexp.MustCompile(`the 5 GHz radio is off`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_wifi" "this" { band_6ghz = { wmm = false } }`,
				ExpectError: regexp.MustCompile(`the 6 GHz radio is off`),
			},
			{
				Config:      fakeConfig + `resource "cr1000_wifi" "this" { band_5ghz = { ssid = "Other" } }`,
				ExpectError: regexp.MustCompile(`name and passphrase only`),
			},
			{
				// A band's own MAC Authentication list, with SON off.
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  band_24ghz = { mac_authentication = { addresses = ["AA:BB:CC:DD:EE:01", "AA:BB:CC:DD:EE:02"] } }
}`,
				Check: func(*tfstate.State) error {
					f := lastForm(t, r)
					wifiCheckForm(t, f, "ui_wireless_singleradio", "1", map[string]string{
						"mac_lst24G_0_0": "AA:BB:CC:DD:EE:01", "mac_lst24G_0_1": "AA:BB:CC:DD:EE:02",
					})
					return nil
				},
			},
			{
				// Removing the first address packs the list.
				Config: fakeConfig + `resource "cr1000_wifi" "this" {
  band_24ghz = { mac_authentication = { addresses = ["AA:BB:CC:DD:EE:02"] } }
}`,
				Check: func(*tfstate.State) error {
					f := lastForm(t, r)
					wifiCheckForm(t, f, "ui_wireless_singleradio", "1", map[string]string{
						"mac_lst24G_0_0": "AA:BB:CC:DD:EE:02", "mac_lst24G_0_1": "",
					})
					return nil
				},
			},
		},
	})
}
