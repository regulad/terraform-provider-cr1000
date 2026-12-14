// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Device Settings page (Devices > Devices > a device's settings, routes
// DeviceSettings and BasicDeviceSettings, chunk 7331) edits one known device,
// found by the MAC in its route among cgi_owl.js's ROD
// known_device_list.known_devices, as the interface's devicesList getter
// lists them (leaving out devices on LAN2's subnet, after cgi_owl.js's
// lan2_ip) [app@236353], [7331@27095]. Its save, SaveDeviceInfo
// [7331@32132], writes cgi_known_devices.js's scratch keys: oie_mac, the MAC
// as the route gives it; oie_name; for a device the router has identified
// (getFsamEnable: it has a model [app@61360]) device_type, an icon name, with
// device_manu, device_model and device_os as the page shows them, else
// oie_type, a code [7331@32458]; device_mobility; device_location, with a new
// custom location also in the first empty cus_lo_<0-32> [7331@32741]; and
// dev_alia_mac and dev_alia_name, parallel |-separated lists of upper-case
// MACs and names, with this device's entry replaced or appended
// [7331@33683]. It sends them in one request, action ui_update_oie, waiting
// 3 s [7331@33720].
//
// The route also loads cgi_firewall_access_control.js, cgi_dmz.js,
// cgi_dns_server.js and cgi_wifi_add_dev_modal.js, for what the page shows
// beside the settings; none holds a key the save writes, so they aren't read.
//
// Unlike the singletons, a router has a device per MAC: this resource is
// keyed and imported by the MAC, and destroying it only forgets it.
const (
	knownDevicesPage = "known_devices"
	owlPage          = "owl"
)

// macPattern is a MAC as the router lists known devices: lower case, colons.
var macPattern = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// deviceNamePattern is what the Name input lets through: its check_input
// strips everything outside [a-zA-Z0-9_+-.], a class whose +-. is a range
// that takes the comma too [7331@26560].
var deviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9_+,.-]+$`)

// deviceTypeCodes maps the Device Types modal's choices, for a device the
// router hasn't identified, to the oie_type codes SaveDeviceInfo writes
// [7331@32458]. extender is written only for a device that is one already:
// the modal doesn't offer it.
var deviceTypeCodes = map[string]int{
	"desktop_laptop": 1,
	"network_camera": 13,
	"mobile":         3,
	"print_server":   12,
	"tablet":         6,
	"set_top_box":    8,
	"extender":       14,
}

// deviceKinds maps what getDevice returns [app@61904] to deviceTypeCodes'
// names, as getDevText names them; anything else is a Desktop/Laptop.
var deviceKinds = map[string]string{
	"Camera":     "network_camera",
	"Smartphone": "mobile",
	"Printer":    "print_server",
	"iPad":       "tablet",
	"STB":        "set_top_box",
	"Extender":   "extender",
}

// deviceMobility maps the Mobility select's options to device_mobility.
var deviceMobility = map[string]string{"portable": "Portable", "stationary": "Stationary"}

// deviceIcons are module 440's device icons [app@46570]: the Device Type
// select's values for an identified device, and the names an icon_id reads
// as.
var deviceIcons = []struct {
	id   int64
	name string
}{
	{0, "Default"}, {10000, "mobile"}, {10001, "iphone"}, {10002, "android"}, {50000, "androidDevice"},
	{70000, "windowsDevice"}, {20001, "computerApple"}, {20002, "computerWindows"}, {20003, "computerLinux"},
	{20004, "computerHP"}, {20005, "computerDell"}, {20006, "computerAsus"}, {20007, "computerAcer"},
	{20008, "computerLenovo"}, {30001, "tabletApple"}, {30002, "tabletWindows"}, {30003, "tabletAndroid"},
	{40001, "netcamera"}, {40002, "lightbulb"}, {40003, "xbox"}, {40004, "sonyPlaystation"}, {40005, "streamer"},
	{40006, "tvAndroid"}, {40007, "tvApple"}, {40700, "tv_samsung"}, {40701, "tv_sony"}, {40100, "printer_cannon"},
	{40101, "printer_hp"}, {40011, "speakers"}, {40012, "ups"}, {40013, "repeater"}, {40014, "airConditioner"},
	{40015, "nas"}, {40016, "doorlock"}, {40017, "motionDetector"}, {40018, "smokeDetector"}, {40020, "bezeqPiper"},
	{40021, "bezeqRepeater"}, {40022, "iRobot"}, {40023, "smartWatch"}, {40024, "appleWatch"}, {40026, "googleHome"},
	{40030, "chromcast"}, {40300, "kindle"}, {21001, "laptop_hp"}, {21002, "laptopApple"}, {21003, "laptopChromeBook"},
	{21004, "laptopMicrosoft"}, {21005, "laptopLenovo"}, {21006, "laptopAcer"}, {21007, "laptopAsus"},
	{40061, "smartBoiler"}, {40060, "smartSwitch"}, {40062, "doorbell"}, {40063, "smartPlug"}, {40064, "smartSocket"},
	{40065, "babyMonitor"}, {40066, "googleHomeMini"}, {40067, "googleHomeMax"}, {40070, "raspberryPi"},
	{40071, "BoseSpeakers"}, {40072, "Medical"}, {40073, "SolarPanel"}, {40074, "StreamerTelenet"}, {40076, "gps"},
	{40077, "smartBicycle"}, {40078, "firewall"}, {40079, "smartScooter"}, {40081, "Nintendo"}, {40082, "VMWARE"},
	{40083, "Motorola"}, {40084, "SmartWeatherStation"}, {90100, "dell"}, {90200, "google"}, {90300, "hp"},
	{90400, "lg"}, {90500, "nest"}, {90600, "philips"}, {90700, "sonos"}, {90800, "sony"}, {90900, "xiaomi"},
	{91000, "samsung"}, {91100, "huawei"}, {91200, "Amazon"}, {91300, "Arduino"}, {10026, "other"},
	{60000, "appleDevice"}, {20000, "Computer"}, {40040, "gameConsole"}, {8000, "smartHomeHub"}, {30000, "tablet"},
	{40010, "voip"}, {40008, "printer"}, {40000, "iot"}, {40025, "amazonAlexa"}, {40027, "amazon_dot"},
	{21000, "laptop_dell"}, {40075, "smartCar"}, {40080, "Wii"}, {90000, "cannon"},
}

func deviceIconNames() []string {
	names := make([]string, len(deviceIcons))
	for i, icon := range deviceIcons {
		names[i] = icon.name
	}
	slices.Sort(names)
	return names
}

// looseString decodes a JSON string, number or boolean as its text, and null
// as "", so that a field the router writes in another type doesn't fail the
// read.
type looseString string

func (s *looseString) UnmarshalJSON(data []byte) error {
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		*s = looseString(str)
		return nil
	}
	if string(data) == "null" {
		*s = ""
		return nil
	}
	*s = looseString(strings.TrimSpace(string(data)))
	return nil
}

// knownDevice is an entry of known_device_list.known_devices, with the
// interface's accessors (module 440's device class, [app@57500]).
type knownDevice struct {
	MAC                looseString `json:"mac"`
	IP                 looseString `json:"ip"`
	Name               looseString `json:"name"`
	Hostname           looseString `json:"hostname"`
	Location           looseString `json:"location"`
	Mobility           looseString `json:"mobility"`
	Device             looseString `json:"device"`
	IconID             looseString `json:"icon_id"`
	UIType             looseString `json:"ui_type"`
	UIModel            looseString `json:"ui_model"`
	UIManufacturer     looseString `json:"ui_manufacturer"`
	UIOS               looseString `json:"ui_os"`
	DeviceManufacturer looseString `json:"device_manufacturer"`
	MACVendor          looseString `json:"mac_vendor"`
	DeviceOS           looseString `json:"device_os"`
	SuggestedName      looseString `json:"suggested_name"`
	DeviceSubModel     looseString `json:"device_sub_model"`
}

// name is getName: the name given, else the host name, else unknown_ and the
// MAC.
func (d knownDevice) name() string {
	switch {
	case d.Name != "":
		return string(d.Name)
	case d.Hostname != "":
		return string(d.Hostname)
	}
	return "unknown_" + strings.ToUpper(strings.ReplaceAll(string(d.MAC), ":", ""))
}

// mobility is getMobility: Portable when none is stored.
func (d knownDevice) mobility() string {
	if d.Mobility == "" {
		return "Portable"
	}
	return string(d.Mobility)
}

// usable is the interface's test of a fingerprint field: set, and not
// holding "null".
func usable(s looseString) bool { return s != "" && !strings.Contains(string(s), "null") }

func (d knownDevice) uiManufacturer() string {
	switch {
	case d.UIManufacturer != "":
		return string(d.UIManufacturer)
	case usable(d.DeviceManufacturer):
		return string(d.DeviceManufacturer)
	case usable(d.MACVendor):
		return string(d.MACVendor)
	}
	return ""
}

func (d knownDevice) uiModel() string {
	if d.UIModel != "" {
		return string(d.UIModel)
	}
	if !usable(d.SuggestedName) {
		return ""
	}
	if usable(d.DeviceSubModel) && !strings.Contains(string(d.SuggestedName), string(d.DeviceSubModel)) {
		return string(d.SuggestedName) + " " + string(d.DeviceSubModel)
	}
	return string(d.SuggestedName)
}

func (d knownDevice) uiOS() string {
	switch {
	case d.UIOS != "":
		return string(d.UIOS)
	case !strings.Contains(string(d.DeviceOS), "null"):
		return string(d.DeviceOS)
	}
	return ""
}

// identified is getFsamEnable: the router has a model for the device, so the
// page offers the icon select in place of the Device Types modal.
func (d knownDevice) identified() bool { return d.uiModel() != "" }

// uiType is getUiType: ui_type, else the icon icon_id names, else Default.
// The page shows an extender's "ext" as "ext-tte" or "ext-me" after its host
// name, and would save that; this reads, and keeps, what the router has.
func (d knownDevice) uiType() string {
	if d.UIType != "" {
		return string(d.UIType)
	}
	if d.IconID != "" {
		if id, err := strconv.ParseFloat(string(d.IconID), 64); err == nil {
			for _, icon := range deviceIcons {
				if float64(icon.id) == id {
					return icon.name
				}
			}
		}
	}
	return "Default"
}

// kind is getDevice: Extender for an extender, else the device field.
func (d knownDevice) kind() string {
	if d.Device == "WIFIEX" || strings.Contains(string(d.Hostname), "E3200") {
		return "Extender"
	}
	return string(d.Device)
}

// typeName is the type attribute's value: the icon name for an identified
// device, else deviceTypeCodes' name.
func (d knownDevice) typeName() string {
	if d.identified() {
		return d.uiType()
	}
	if name, ok := deviceKinds[d.kind()]; ok {
		return name
	}
	return "desktop_laptop"
}

// errDeviceGone is a MAC the router doesn't list.
var errDeviceGone = errors.New("the router lists no such device")

// findDevice finds a device among those the page can edit.
func findDevice(p pages, mac string) (knownDevice, error) {
	var list struct {
		KnownDevices []*knownDevice `json:"known_devices"`
	}
	if err := p.rod(owlPage, "known_device_list", &list); err != nil {
		return knownDevice{}, err
	}
	// devicesList's prefix: lan2_ip's first three fields, and a dot.
	octets := strings.Split(p.value(owlPage, "lan2_ip"), ".")
	lan2 := strings.Join(octets[:min(3, len(octets))], ".") + "."
	for _, d := range list.KnownDevices {
		if d == nil {
			break // As devicesList stops.
		}
		if lan2 != "." && strings.Contains(string(d.IP), lan2) {
			continue // A device on LAN2, which the interface doesn't list.
		}
		if strings.EqualFold(string(d.MAC), mac) {
			return *d, nil
		}
	}
	return knownDevice{}, fmt.Errorf("%w: %s", errDeviceGone, mac)
}

type deviceModel struct {
	ID       types.String `tfsdk:"id"`
	MAC      types.String `tfsdk:"mac"`
	Name     types.String `tfsdk:"name"`
	Type     types.String `tfsdk:"type"`
	Location types.String `tfsdk:"location"`
	Mobility types.String `tfsdk:"mobility"`
}

// deviceResource is `cr1000_device`: the singleton framework, read and written
// per device by the model's MAC, with its own Read, which forgets a device
// the router no longer lists, and its own import, by MAC.
type deviceResource struct {
	singleton[deviceModel]
}

var (
	_ resource.Resource                = &deviceResource{}
	_ resource.ResourceWithImportState = &deviceResource{}
)

// NewDeviceResource returns `cr1000_device`.
func NewDeviceResource() resource.Resource {
	return &deviceResource{singleton[deviceModel]{
		name:  "device",
		what:  "the device's settings",
		pages: []string{knownDevicesPage, owlPage},
		schema: schema.Schema{
			MarkdownDescription: "One device the router knows, by its MAC, as its Device Settings page " +
				"(Devices > Devices > the device) sets it: its name, type, location, and mobility. Creating this " +
				"resource adopts the device's settings, importing it takes the MAC, and destroying it changes " +
				"nothing on the router. A device the router stops listing is dropped from state.",
			Attributes: map[string]schema.Attribute{
				"id": schema.StringAttribute{
					MarkdownDescription: "The device's MAC.",
					Computed:            true,
					PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
				},
				"mac": schema.StringAttribute{
					MarkdownDescription: "The device's MAC, as the router lists it: lower case, with colons " +
						"(`oie_mac`). Changing it adopts another device.",
					Required:      true,
					PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
					Validators: []validator.String{stringvalidator.RegexMatches(macPattern,
						"must be a MAC in lower case with colons, such as 00:11:22:aa:bb:cc")},
				},
				"name": storedString("The device's name (`oie_name`, and its entry in `dev_alia_name`): letters, digits, "+
					"`_`, `+`, `,`, `-` and `.`, as the page's input lets through. Without one, the router names the "+
					"device after its host name, and the page saves that name with any change; so does this resource.",
					stringvalidator.RegexMatches(deviceNamePattern, "must be letters, digits, `_`, `+`, `,`, `-` and `.`")),
				"type": storedString("The device's type. A device the router has identified, one the page shows a " +
					"model for, takes one of the page's icon names (`device_type`), such as `computerApple` or `Default`; " +
					"applying refuses another and lists them. Any other device takes one " +
					"of " + quoted(enumNames(deviceTypeMapNames())) + " (`oie_type`); `extender` only for a device that is " +
					"one already, as the page offers it. The router decides which kind a device is, and the type is " +
					"checked against that kind when it changes."),
				"location": storedString("Where the device is (`device_location`): "+quoted(rooms)+", any other text as "+
					"a custom location (kept in the first empty `cus_lo_<n>` as the page keeps it, unless one holds it "+
					"already), or empty for none.",
					stringvalidator.NoneOf("Select", "Custom")),
				"mobility": storedString("Whether the device moves (`device_mobility`): "+quoted(enumNames(deviceMobility))+
					". The page shows a device without one as portable, and saves it so; so does this resource.",
					stringvalidator.OneOf(enumNames(deviceMobility)...)),
			},
		},
		read: func(p pages, prior *deviceModel) (*deviceModel, error) {
			mac := prior.MAC.ValueString()
			d, err := findDevice(p, mac)
			if err != nil {
				return nil, err
			}
			mobility := d.mobility()
			for name, stored := range deviceMobility {
				if stored == mobility {
					mobility = name
				}
			}
			return &deviceModel{
				ID:       types.StringValue(mac),
				MAC:      types.StringValue(mac),
				Name:     types.StringValue(d.name()),
				Type:     types.StringValue(d.typeName()),
				Location: types.StringValue(string(d.Location)),
				Mobility: types.StringValue(mobility),
			}, nil
		},
		writes: deviceWrites,
	}}
}

// deviceTypeMapNames is deviceTypeCodes as a map for enumNames.
func deviceTypeMapNames() map[string]string {
	m := map[string]string{}
	for name := range deviceTypeCodes {
		m[name] = name
	}
	return m
}

// deviceWrites is SaveDeviceInfo's request: every key the page sets, from
// the plan where it is known and the device's current settings elsewhere, as
// the page fills its form; the change set leaves out those the router's
// scratch keys hold already, as diffCfg does.
func deviceWrites(p pages, plan, _, _ *deviceModel) ([]client.Write, error) {
	mac := plan.MAC.ValueString()
	d, err := findDevice(p, mac)
	if err != nil {
		return nil, err
	}
	name, typ, location, mobility := d.name(), d.typeName(), string(d.Location), d.mobility()
	if known(plan.Name) {
		name = plan.Name.ValueString()
	}
	if known(plan.Type) {
		typ = plan.Type.ValueString()
	}
	if known(plan.Location) {
		location = plan.Location.ValueString()
	}
	if known(plan.Mobility) {
		if stored, ok := deviceMobility[plan.Mobility.ValueString()]; ok {
			mobility = stored
		}
	}
	if name == d.name() && typ == d.typeName() && location == string(d.Location) && mobility == d.mobility() {
		return nil, nil // The page's dataChanged.
	}

	c := newChanges(p)
	c.set(knownDevicesPage, "oie_mac", string(d.MAC))
	c.set(knownDevicesPage, "oie_name", name)
	if d.identified() {
		if typ != d.typeName() && !slices.Contains(deviceIconNames(), typ) {
			return nil, fmt.Errorf("the router has identified %s, so its type is one of the page's icon names, not %q: %s",
				mac, typ, strings.Join(deviceIconNames(), ", "))
		}
		c.set(knownDevicesPage, "device_manu", d.uiManufacturer())
		c.set(knownDevicesPage, "device_model", d.uiModel())
		c.set(knownDevicesPage, "device_os", d.uiOS())
		c.set(knownDevicesPage, "device_type", typ)
	} else {
		code, ok := deviceTypeCodes[typ]
		if !ok {
			return nil, fmt.Errorf("the router hasn't identified %s, so its type is one of %s, not %q",
				mac, strings.Join(enumNames(deviceTypeMapNames()), ", "), typ)
		}
		if typ == "extender" && d.typeName() != "extender" {
			return nil, fmt.Errorf("%s isn't an extender, and the page offers extender only for one", mac)
		}
		c.set(knownDevicesPage, "oie_type", strconv.Itoa(code))
	}
	c.set(knownDevicesPage, "device_mobility", mobility)
	if err := setDeviceLocation(p, c, location); err != nil {
		return nil, err
	}
	aliasMACs, aliasNames := deviceAliases(p, d, name)
	c.set(knownDevicesPage, "dev_alia_name", aliasNames)
	c.set(knownDevicesPage, "dev_alia_mac", aliasMACs)
	return []client.Write{{Action: "ui_update_oie", Changes: c.list(), Wait: 3 * time.Second}}, nil
}

// setDeviceLocation sets device_location as the page does: a room or a
// custom location the router keeps already as it is, a new custom location
// also into the first empty cus_lo_<n> of 0 to 32 [7331@32741].
func setDeviceLocation(p pages, c *changeSet, location string) error {
	if location == "" || slices.Contains(rooms, location) {
		c.set(knownDevicesPage, "device_location", location)
		return nil
	}
	for n := 0; n <= 128; n++ { // The page lists cus_lo_0 to cus_lo_128.
		if v := p.value(knownDevicesPage, fmt.Sprintf("cus_lo_%d", n)); v == location {
			c.set(knownDevicesPage, "device_location", location)
			return nil
		}
	}
	for n := 0; n <= 32; n++ {
		key := fmt.Sprintf("cus_lo_%d", n)
		if p.value(knownDevicesPage, key) != "" {
			continue
		}
		// setCfg ignores a key the page doesn't define, as the page would.
		if p.has(knownDevicesPage, key) {
			c.set(knownDevicesPage, key, location)
		}
		c.set(knownDevicesPage, "device_location", location)
		return nil
	}
	// The page would overwrite cus_lo_33 here; this refuses instead.
	return fmt.Errorf("the router's custom locations cus_lo_0 to cus_lo_32 are all taken, so %q can't be added", location)
}

// deviceAliases are dev_alia_mac and dev_alia_name with the device's entry
// replaced, or appended, as SaveDeviceInfo builds them [7331@33683].
func deviceAliases(p pages, d knownDevice, name string) (macs, names string) {
	oldMACs := strings.Split(p.value(knownDevicesPage, "dev_alia_mac"), "|")
	oldNames := strings.Split(p.value(knownDevicesPage, "dev_alia_name"), "|")
	upper := strings.ToUpper(string(d.MAC))
	var outMACs, outNames []string
	found := false
	for i, m := range oldMACs {
		if m == "" || m == "undefined" {
			continue
		}
		if m == upper {
			outMACs, outNames = append(outMACs, upper), append(outNames, name)
			found = true
			continue
		}
		n := ""
		if i < len(oldNames) {
			n = oldNames[i]
		}
		outMACs, outNames = append(outMACs, m), append(outNames, n)
	}
	if !found {
		outMACs, outNames = append(outMACs, upper), append(outNames, name)
	}
	return strings.Join(outMACs, "|"), strings.Join(outNames, "|")
}

// Read reads the device, and forgets it when the router no longer lists it.
func (r *deviceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state deviceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	r.session(ctx, &resp.Diagnostics, func(s *client.Session) {
		p, err := readPages(ctx, s, r.pages)
		if err != nil {
			resp.Diagnostics.AddError("Reading "+r.what, err.Error())
			return
		}
		out, err := r.read(p, &state)
		if errors.Is(err, errDeviceGone) {
			resp.Diagnostics.AddWarning("The device is gone",
				fmt.Sprintf("The router no longer lists %s, so `cr1000_device` forgets it.", state.MAC.ValueString()))
			resp.State.RemoveResource(ctx)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Reading "+r.what, err.Error())
			return
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, out)...)
	})
}

// ImportState takes the device's MAC.
func (r *deviceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	mac := strings.ToLower(req.ID)
	if !macPattern.MatchString(mac) {
		resp.Diagnostics.AddError("Invalid import ID",
			"Import `cr1000_device` by the device's MAC, such as 00:11:22:aa:bb:cc.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), mac)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("mac"), mac)...)
}
