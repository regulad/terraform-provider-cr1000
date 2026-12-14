// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// wifiRadioRouter is a fake router whose Radio Management pages and access
// point settings hold what the CR1000B's snapshot does: every radio on with
// channel Auto, widths 20/40, 80 (stored as "4") and 160 MHz, compatibility
// modes, channels kept, DFS on, and every MTU automatic.
func wifiRadioRouter() *fakerouter.Router {
	r := fakerouter.New()
	for k, v := range map[string]string{
		"Wireless_enable24G": "1", "Wireless_enable5G_H": "1", "Wireless_enable6G": "1",
		"Wireless_mode24G": "bgnhe", "Wireless_mode24G_he": "1", "Wireless_mode24G_turboqam": "1",
		"Wireless_mode5G_H": "anvhe", "Wireless_mode5G_H_he": "1", "Wireless_mode5G_H_turboqam": "1",
		"Wireless_mode6G": "he", "Wireless_mode6G_he": "1", "Wireless_mode6G_turboqam": "1",
		"iot_enable": "0", "mesh_enable": "1", "triband_mode": "2",
		"security_type24G": "wpa2wpa3", "security_type5G_H": "wpa2wpa3", "security_type6G": "wpa3",
		"wl_enable24G": "1", "wl_enable5G_H": "1", "wl_enable6G": "1",
	} {
		r.Set(wifiChannelSettingsPage, k, v)
	}
	for _, page := range []string{wifiChannelSettingsPage, wifiChannelPage} {
		for k, v := range map[string]string{
			"channel_keep24G": "1", "channel_keep5G_H": "1", "channel_keep6G": "1", "wireless_dfs_H": "1",
			"wireless_channel24G": "0", "wireless_channel5G_H": "0", "wireless_channel6G": "0",
			wifiWidthPrefix + "24G": "2", wifiWidthPrefix + "5G_H": "4", wifiWidthPrefix + "6G": "5",
		} {
			r.Set(page, k, v)
		}
	}
	for _, b := range wifiBands {
		r.Set(wifiNetConnectionsPage, b.mtu+"_mtu_enable", "0")
		r.Set(wifiNetConnectionsPage, b.mtu+"_mtu", "1500")
		r.Set(wifiNetConnectionsPage, b.mtu+"_name", b.label+" Wi-Fi Access Point ")
	}
	r.ROD[wifiChannelSettingsPage] = map[string]any{"curr_channel24G": "1", "wifi_bh": ""}
	return r
}

const wifiRadioSnapshotConfig = fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = {
    enabled  = true
    channel  = "auto"
    width    = "20/40"
    mode     = "compatibility"
    mtu_mode = "auto"
    mtu      = 1500
  }
  band_5ghz = {
    enabled  = true
    channel  = "auto"
    width    = "80"
    mode     = "compatibility"
    mtu_mode = "auto"
    mtu      = 1500
  }
  band_6ghz = {
    enabled  = true
    channel  = "auto"
    width    = "160"
    mode     = "compatibility"
    mtu_mode = "auto"
    mtu      = 1500
  }
  keep_channel = true
  dfs_channels = true
}`

func TestWifiRadioResource(t *testing.T) {
	r := wifiRadioRouter()
	var mark int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing.
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_wifi_radio.this", "band_5ghz.width", "80"),
					resource.TestCheckResourceAttr("cr1000_wifi_radio.this", "band_6ghz.channel", "auto"),
					resource.TestCheckResourceAttr("cr1000_wifi_radio.this", "band_24ghz.mode", "compatibility"),
					resource.TestCheckResourceAttr("cr1000_wifi_radio.this", "band_24ghz.mtu_mode", "auto"),
					resource.TestCheckResourceAttr("cr1000_wifi_radio.this", "keep_channel", "true"),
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
				Config: wifiRadioSnapshotConfig,
				ConfigPlanChecks: resource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{plancheck.ExpectEmptyPlan()},
				},
			},
			{
				// A channel and width: ui_wireless_single.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_5ghz = { channel = "36", width = "160" }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{
						"wireless_channel5G_H": "36", wifiWidthPrefix + "5G_H": "5",
					})
					return nil
				},
			},
			{
				// A channel alone resets the width as the page does; 165
				// takes only 20 MHz.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_5ghz = { channel = "165", width = "160" }
}`,
				ExpectError: regexp.MustCompile(`offers\s+.20.\s+MHz\s+on\s+channel\s+165`),
			},
			{
				// Turning a radio off alone: ui_wireless_singleradio with its
				// bit.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = { enabled = false }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_singleradio", "1", map[string]string{"Wireless_enable24G": "0"})
					return nil
				},
			},
			{
				// The channel can't change while the radio is off.
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = { enabled = false, channel = "6", width = "20" }
}`,
				ExpectError: regexp.MustCompile(`only\s+while\s+the\s+radio\s+is\s+on`),
			},
			{
				// The scan settings and an access point's MTU: their own
				// requests.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz   = { enabled = false, mtu_mode = "manual", mtu = 1400 }
  keep_channel = false
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 2 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{
						"channel_keep24G": "0", "channel_keep5G_H": "0", "channel_keep6G": "0",
					})
					wifiCheckForm(t, forms[1], "ui_mtu_settings", "", map[string]string{"24g_mtu_enable": "1", "24g_mtu": "1400"})
					return nil
				},
			},
			{
				// The MTU is written only in manual mode.
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = { mtu_mode = "auto", mtu = 1300 }
}`,
				ExpectError: regexp.MustCompile(`only\s+with\s+mtu_mode\s+manual`),
			},
			{
				ResourceName:      "cr1000_wifi_radio.this",
				ImportState:       true,
				ImportStateId:     "cr1000",
				ImportStateVerify: true,
			},
		},
	})
}

// The 6 GHz radio decides whether the 6 GHz network serves every device:
// turning it off where the security is wpa2wpa3 is refused, as the router
// keeps no backup security, and turning it on forces the 2.4 and 5 GHz
// modes and security and turns the IoT network on.
func TestWifiRadio6GHz(t *testing.T) {
	r := wifiRadioRouter()
	var mark int
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_wifi_radio" "this" { band_6ghz = { enabled = false } }`,
				ExpectError: regexp.MustCompile(`backup\s+security\s+this`),
			},
			{
				PreConfig: func() {
					r.Set(wifiChannelSettingsPage, "security_type24G", "wpa2")
					r.Set(wifiChannelSettingsPage, "security_type5G_H", "wpa3")
				},
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" { band_6ghz = { enabled = false } }`,
				Check: func(*tfstate.State) error {
					wifiCheckForm(t, lastForm(t, r), "ui_wireless_singleradio", "4", map[string]string{"Wireless_enable6G": "0"})
					return nil
				},
			},
			{
				// With the 6 GHz radio off, the modes may change.
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = { mode = "legacy" }
  band_6ghz  = { enabled = false }
}`,
				Check: func(*tfstate.State) error {
					wifiCheckForm(t, lastForm(t, r), "ui_wireless_single", "", map[string]string{
						"Wireless_mode24G": "bgn", "Wireless_mode24G_he": "0", "Wireless_mode24G_turboqam": "0",
					})
					return nil
				},
			},
			{
				// Turning it on keeps the modes at compatibility.
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = { mode = "legacy" }
  band_6ghz  = { enabled = true }
}`,
				ExpectError: regexp.MustCompile(`5\s+GHz\s+modes\s+at\s+compatibility`),
			},
			{
				PreConfig: func() { mark = formCount(r) },
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_24ghz = { mode = "compatibility" }
  band_6ghz  = { enabled = true }
}`,
				Check: func(*tfstate.State) error {
					forms := wifiFormsSince(r, mark)
					if len(forms) != 1 {
						t.Fatalf("the change sent %d forms", len(forms))
					}
					wifiCheckForm(t, forms[0], "ui_wireless_single", "", map[string]string{
						"Wireless_enable6G": "1", "Wireless_mode24G": "bgnhe", "Wireless_mode24G_he": "1",
						"Wireless_mode24G_turboqam": "1", "security_type24G": "wpa2wpa3", "iot_enable": "1",
					})
					return nil
				},
			},
			{
				// With it on, the modes can't change.
				Config: fakeConfig + `resource "cr1000_wifi_radio" "this" {
  band_5ghz = { mode = "legacy" }
}`,
				ExpectError: regexp.MustCompile(`5\s+GHz\s+modes\s+at\s+compatibility`),
			},
		},
	})
}
