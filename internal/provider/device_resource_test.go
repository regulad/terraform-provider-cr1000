// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	tfstate "github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/regulad/terraform-provider-cr1000/internal/fakerouter"
)

// deviceScratchKeys are cgi_known_devices.js's keys the page's save fills
// for one device.
var deviceScratchKeys = []string{
	"oie_mac", "oie_name", "oie_type", "device_type", "device_manu", "device_model", "device_os",
	"device_mobility", "device_location",
}

// deviceTypeOf is what the fake router makes of an oie_type code: the
// getDevice values the page reads back.
var deviceTypeOf = map[string]string{
	"1": "PC", "13": "Camera", "3": "Smartphone", "12": "Printer", "6": "iPad", "8": "STB", "14": "WIFIEX",
}

// deviceRouter serves cgi_known_devices.js and cgi_owl.js with devices, and
// stands in for the router's ui_update_oie: at each load of cgi_owl.js, it
// applies each new save's scratch keys to the device oie_mac names, then
// empties them.
func deviceRouter(devices []map[string]any) *fakerouter.Router {
	r := fakerouter.New()
	for _, key := range append([]string{"dev_alia_mac", "dev_alia_name", "lan_ip"}, deviceScratchKeys...) {
		r.Set(knownDevicesPage, key, "")
	}
	for n := range 65 {
		r.Set(knownDevicesPage, fmt.Sprintf("cus_lo_%d", n), "")
	}
	r.Set(owlPage, "lan2_ip", "192.168.200.1")
	r.Set(owlPage, "sys_hostName", "CR1000B")
	applied := 0
	defer r.Lock()()
	r.ROD[owlPage] = map[string]any{"known_device_list": func() any {
		// The server holds the router's lock while it renders.
		for ; applied < len(r.Forms); applied++ {
			if r.Forms[applied].Action != "ui_update_oie" {
				continue
			}
			s := r.Cfg[knownDevicesPage]
			for _, d := range devices {
				if d["mac"] != s["oie_mac"] {
					continue
				}
				d["name"], d["location"], d["mobility"] = s["oie_name"], s["device_location"], s["device_mobility"]
				if s["device_type"] != "" {
					d["ui_type"], d["ui_manufacturer"], d["ui_model"], d["ui_os"] =
						s["device_type"], s["device_manu"], s["device_model"], s["device_os"]
				} else {
					d["device"] = deviceTypeOf[s["oie_type"]]
				}
			}
			for _, key := range deviceScratchKeys {
				s[key] = ""
			}
		}
		return map[string]any{"known_devices": devices}
	}}
	return r
}

// knownDeviceEntry is a known device with the fields the interface reads,
// as the snapshot's entries have them.
func knownDeviceEntry(mac, ip, hostname, suggested string) map[string]any {
	return map[string]any{
		"mac": mac, "ip": ip, "hostname": hostname, "name": "", "location": "", "mobility": "", "device": "",
		"icon_id": 0, "ui_type": "", "ui_model": "", "ui_manufacturer": "", "ui_os": "",
		"device_manufacturer": "(None)", "mac_vendor": "", "device_os": "(None)", "suggested_name": suggested,
		"device_sub_model": "(None)", "activity": 1, "display": "0",
	}
}

func TestDeviceResource(t *testing.T) {
	printer := knownDeviceEntry("02:00:00:aa:bb:01", "10.0.0.20", "printer-1", "")
	r := deviceRouter([]map[string]any{printer})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		CheckDestroy: func(*tfstate.State) error {
			if n := formCount(r); n != 2 {
				t.Errorf("destroying sent forms: %d in all", n)
			}
			return nil
		},
		Steps: []resource.TestStep{
			{
				// Adopting with nothing set writes nothing. The device has no
				// name, so it reads as its host name, and no mobility, so it
				// reads as portable, as the page shows them.
				Config: fakeConfig + `resource "cr1000_device" "printer" { mac = "02:00:00:aa:bb:01" }`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_device.printer", "id", "02:00:00:aa:bb:01"),
					resource.TestCheckResourceAttr("cr1000_device.printer", "name", "printer-1"),
					resource.TestCheckResourceAttr("cr1000_device.printer", "type", "desktop_laptop"),
					resource.TestCheckResourceAttr("cr1000_device.printer", "location", ""),
					resource.TestCheckResourceAttr("cr1000_device.printer", "mobility", "portable"),
					func(*tfstate.State) error {
						if n := formCount(r); n != 0 {
							t.Errorf("adopting sent %d forms", n)
						}
						return nil
					},
				),
			},
			{
				// The save is the page's one request.
				Config: fakeConfig + `resource "cr1000_device" "printer" {
  mac      = "02:00:00:aa:bb:01"
  name     = "Office-Printer"
  type     = "print_server"
  location = "Office"
  mobility = "stationary"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_device.printer", "type", "print_server"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						want := map[string]string{
							"oie_mac": "02:00:00:aa:bb:01", "oie_name": "Office-Printer", "oie_type": "12",
							"device_mobility": "Stationary", "device_location": "Office",
							"dev_alia_name": "Office-Printer", "dev_alia_mac": "02:00:00:AA:BB:01",
						}
						if f.Action != "ui_update_oie" || f.Params != "" || !sameSet(f.Set, want) {
							t.Errorf("the save sent %+v, want %v", f, want)
						}
						return nil
					},
				),
			},
			{
				// A custom location goes into the first empty cus_lo_<n>.
				// The alias lists the router has already aren't resent.
				Config: fakeConfig + `resource "cr1000_device" "printer" {
  mac      = "02:00:00:aa:bb:01"
  name     = "Office-Printer"
  type     = "print_server"
  location = "Attic"
  mobility = "stationary"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_device.printer", "location", "Attic"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						want := map[string]string{
							"oie_mac": "02:00:00:aa:bb:01", "oie_name": "Office-Printer", "oie_type": "12",
							"device_mobility": "Stationary", "device_location": "Attic", "cus_lo_0": "Attic",
						}
						if f.Action != "ui_update_oie" || !sameSet(f.Set, want) {
							t.Errorf("the save sent %+v, want %v", f, want)
						}
						return nil
					},
				),
			},
			{
				ResourceName:      "cr1000_device.printer",
				ImportState:       true,
				ImportStateId:     "02:00:00:AA:BB:01",
				ImportStateVerify: true,
			},
		},
	})
}

// A device the router has identified takes an icon name, written with the
// make, model and OS the page shows.
func TestDeviceIdentified(t *testing.T) {
	camera := knownDeviceEntry("02:00:00:aa:bb:02", "10.0.0.21", "cam", "Acme Camera")
	camera["device_manufacturer"], camera["device_os"], camera["icon_id"] = "Acme", "Embedded", 40001
	camera["device_sub_model"] = "125M"
	r := deviceRouter([]map[string]any{camera})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config: fakeConfig + `resource "cr1000_device" "camera" { mac = "02:00:00:aa:bb:02" }`,
				Check:  resource.TestCheckResourceAttr("cr1000_device.camera", "type", "netcamera"),
			},
			{
				Config: fakeConfig + `resource "cr1000_device" "camera" {
  mac  = "02:00:00:aa:bb:02"
  type = "network_camera"
}`,
				ExpectError: regexp.MustCompile(`its\s+type\s+is\s+one\s+of\s+the\s+page.s\s+icon\s+names`),
			},
			{
				Config: fakeConfig + `resource "cr1000_device" "camera" {
  mac  = "02:00:00:aa:bb:02"
  type = "doorbell"
}`,
				Check: resource.ComposeTestCheckFunc(
					resource.TestCheckResourceAttr("cr1000_device.camera", "type", "doorbell"),
					func(*tfstate.State) error {
						f := lastForm(t, r)
						want := map[string]string{
							"oie_mac": "02:00:00:aa:bb:02", "oie_name": "cam", "device_type": "doorbell",
							"device_manu": "Acme", "device_model": "Acme Camera 125M", "device_os": "Embedded",
							"device_mobility": "Portable", "dev_alia_name": "cam", "dev_alia_mac": "02:00:00:AA:BB:02",
						}
						if f.Action != "ui_update_oie" || !sameSet(f.Set, want) {
							t.Errorf("the save sent %+v, want %v", f, want)
						}
						return nil
					},
				),
			},
		},
	})
}

// A device the router doesn't list, or lists on LAN2, can't be adopted; one
// it stops listing is forgotten.
func TestDeviceGone(t *testing.T) {
	phone := knownDeviceEntry("02:00:00:aa:bb:03", "10.0.0.22", "phone", "")
	guest := knownDeviceEntry("02:00:00:aa:bb:04", "192.168.200.10", "guest", "")
	devices := []map[string]any{phone, guest}
	r := deviceRouter(devices)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps: []resource.TestStep{
			{
				Config:      fakeConfig + `resource "cr1000_device" "guest" { mac = "02:00:00:aa:bb:04" }`,
				ExpectError: regexp.MustCompile(`lists no such device`),
			},
			{
				Config: fakeConfig + `resource "cr1000_device" "phone" { mac = "02:00:00:aa:bb:03" }`,
			},
			{
				PreConfig: func() {
					defer r.Lock()()
					phone["mac"] = "02:00:00:aa:bb:ff"
				},
				Config:             fakeConfig + `resource "cr1000_device" "phone" { mac = "02:00:00:aa:bb:03" }`,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}

// Importing a device with its settings written out plans nothing.
func TestDeviceImportSnapshot(t *testing.T) {
	r := deviceRouter([]map[string]any{knownDeviceEntry("02:00:00:aa:bb:05", "10.0.0.23", "tv", "")})
	config := fakeConfig + `resource "cr1000_device" "tv" {
  mac      = "02:00:00:aa:bb:05"
  name     = "tv"
  type     = "desktop_laptop"
  location = ""
  mobility = "portable"
}`
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: withFakeRouter(t, r),
		Steps:                    importPlanSteps("cr1000_device.tv", "02:00:00:aa:bb:05", config),
	})
	if n := formCount(r); n != 0 {
		t.Errorf("importing sent %d forms", n)
	}
}
