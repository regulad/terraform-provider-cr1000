// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// DHCP Connections and DHCP Connection Settings (Network Settings > IPv4
// Address Distribution > DHCP Connections, chunks 8390, 4683 and 2242) edit
// cgi_ip_distribution.js's static leases, in slots n 0 to 127: static_mac_<n>,
// static_ip_<n> and static_name_<n>. A reservation is known by its MAC. Add
// writes the first slot from 0 to 126 whose MAC is empty, or else 127, and
// sets static_enable0 to "1"; edit rewrites its slot and sets static_enable0;
// remove blanks its slot, without renumbering. Each saves with no action,
// waiting 5 s (spec 8.3, 9.3, 9.4). This resource sends every change in one
// save, as the page would after several such edits.
// The page falls back to slot 127 whether or not it is empty, writing over
// any reservation there; this resource takes slot 127 only when it is empty.
const staticSlots = 128

var (
	reservationMAC  = regexp.MustCompile(`^([0-9A-F]{2}:){5}[0-9A-F]{2}$`)
	reservationName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

var dhcpReservationType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"mac":       types.StringType,
	"address":   types.StringType,
	"host_name": types.StringType,
}}

type dhcpReservationsModel struct {
	ID           types.String `tfsdk:"id"`
	Reservations types.Set    `tfsdk:"reservations"`
}

type dhcpReservationModel struct {
	MAC      types.String `tfsdk:"mac"`
	Address  types.String `tfsdk:"address"`
	HostName types.String `tfsdk:"host_name"`
}

// reservation is a reservation as a slot holds it.
type reservation struct{ mac, address, name string }

// readReservations reads the reservation slots; a slot holds one when any of
// its keys is set. The list zips the three keys' values after dropping the
// empty ones, which misaligns rows when a slot is half set (spec 8.2); this
// resource reads each slot as it is, so that a half-set one is removed.
func readReservations(p pages) []slotRow[reservation] {
	var rows []slotRow[reservation]
	for n := range staticSlots {
		r := reservation{
			mac:     p.value(ipDistributionPage, slotKey("static_mac_", n)),
			address: p.value(ipDistributionPage, slotKey("static_ip_", n)),
			name:    p.value(ipDistributionPage, slotKey("static_name_", n)),
		}
		if r != (reservation{}) {
			rows = append(rows, slotRow[reservation]{n, r})
		}
	}
	return rows
}

func plannedReservations(s types.Set) ([]reservation, error) {
	var models []dhcpReservationModel
	if diags := s.ElementsAs(context.Background(), &models, false); diags.HasError() {
		return nil, fmt.Errorf("reading the planned reservations: %v", diags)
	}
	out := make([]reservation, 0, len(models))
	for _, m := range models {
		out = append(out, reservation{mac: m.MAC.ValueString(), address: m.Address.ValueString(), name: m.HostName.ValueString()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mac < out[j].mac })
	return out, nil
}

// checkReservationAddress is examine_settings's checks of an address alone
// (2242.d17cee3a.js@13001): a last octet other than 0 and 255, and not 100 to
// 150, which Verizon's managed devices use.
func checkReservationAddress(a netip.Addr) error {
	switch d := lastOctet(a); {
	case d == 0 || d == 255:
		return fmt.Errorf("%s: the last octet can't be 0 or 255", a)
	case d >= 100 && d <= 150:
		return fmt.Errorf("%s: addresses ending in 100 to 150 are reserved for Verizon's managed devices", a)
	}
	return nil
}

// NewDHCPReservationsResource returns `cr1000_dhcp_reservations`.
func NewDHCPReservationsResource() resource.Resource {
	return &singleton[dhcpReservationsModel]{
		name:  "dhcp_reservations",
		what:  "the DHCP reservations",
		pages: []string{ipDistributionPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's DHCP reservations (static leases), as Network Settings > IPv4 Address " +
				"Distribution > DHCP Connections lists them: every one, so that a reservation the configuration doesn't " +
				"name is removed, and `reservations = []` keeps the router without any. The router has one list: " +
				"creating this resource adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"reservations": schema.SetNestedAttribute{
					MarkdownDescription: "The reservations, at most 128, each with its own MAC, address, and host name. " +
						"A reservation whose address or host name changes is rewritten in its slot; one whose MAC " +
						"changes is removed and added, as the page can't change a MAC.",
					Required:   true,
					Validators: []validator.Set{setvalidator.SizeAtMost(staticSlots)},
					NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
						"mac": schema.StringAttribute{
							MarkdownDescription: "The device's MAC (`static_mac_<n>`), as the page writes it: six " +
								"two-digit uppercase hexadecimal bytes joined by colons, such as `AA:BB:CC:DD:EE:FF`, " +
								"neither all zeros nor all ones.",
							Required: true,
							Validators: []validator.String{stringCheck{
								description: "a MAC as AA:BB:CC:DD:EE:FF",
								check: func(s string) error {
									switch {
									case !reservationMAC.MatchString(s):
										return fmt.Errorf("%q: write a MAC as six uppercase hexadecimal bytes joined by colons, as the page stores it", s)
									case s == "00:00:00:00:00:00" || s == "FF:FF:FF:FF:FF:FF":
										return fmt.Errorf("%q: the page refuses it", s)
									}
									return nil
								},
							}},
						},
						"address": schema.StringAttribute{
							MarkdownDescription: "The address reserved (`static_ip_<n>`): inside the LAN, not the router's " +
								"own, with a last octet other than 0, 255 and 100 to 150, which Verizon's managed devices " +
								"use, and not leased to another device.",
							Required:   true,
							Validators: []validator.String{ipv4Check("an IPv4 address the page takes for a reservation", checkReservationAddress)},
						},
						"host_name": schema.StringAttribute{
							MarkdownDescription: "The host name (`static_name_<n>`): 1 to 63 letters, digits, `.`, `_` and `-`.",
							Required:            true,
							Validators: []validator.String{
								stringvalidator.LengthBetween(1, 63),
								stringvalidator.RegexMatches(reservationName, "may hold only letters, digits, ., _ and -"),
							},
						},
					}},
				},
			},
		},
		validate: func(config *dhcpReservationsModel, diags *diag.Diagnostics) {
			if config.Reservations.IsNull() || !fullyKnown(config.Reservations) {
				return
			}
			rs, err := plannedReservations(config.Reservations)
			if err != nil {
				diags.AddAttributeError(path.Root("reservations"), "Invalid reservations", err.Error())
				return
			}
			macs, addrs, names := map[string]bool{}, map[string]bool{}, map[string]bool{}
			for _, r := range rs {
				for _, u := range []struct {
					seen  map[string]bool
					value string
					what  string
				}{{macs, strings.ToUpper(r.mac), "MAC " + r.mac}, {addrs, r.address, "address " + r.address}, {names, strings.ToLower(r.name), "host name " + r.name}} {
					if u.seen[u.value] {
						diags.AddAttributeError(path.Root("reservations"), "Duplicate reservation",
							fmt.Sprintf("The %s is in two reservations; the page requires each to be unique.", u.what))
					}
					u.seen[u.value] = true
				}
			}
		},
		read: func(p pages, prior *dhcpReservationsModel) (*dhcpReservationsModel, error) {
			var rs []reservation
			for _, r := range readReservations(p) {
				rs = append(rs, r.value)
			}
			elems := []attr.Value{}
			for _, r := range uniqueValues(rs) {
				elems = append(elems, types.ObjectValueMust(dhcpReservationType.AttrTypes, map[string]attr.Value{
					"mac":       types.StringValue(r.mac),
					"address":   types.StringValue(r.address),
					"host_name": types.StringValue(r.name),
				}))
			}
			return &dhcpReservationsModel{ID: keepID(prior.ID), Reservations: types.SetValueMust(dhcpReservationType, elems)}, nil
		},
		writes: func(p pages, plan, _, _ *dhcpReservationsModel) ([]client.Write, error) {
			want, err := plannedReservations(plan.Reservations)
			if err != nil {
				return nil, err
			}
			planned := map[string]bool{}
			for _, r := range want {
				planned[r.mac] = true
			}
			st := newSlotStore(p, ipDistributionPage)
			// Removes: the rows whose MAC the plan lacks, and any repeat of a
			// MAC, which the page would never write.
			slotOf := map[string]int{}
			for _, r := range readReservations(p) {
				if _, seen := slotOf[r.value.mac]; planned[r.value.mac] && !seen {
					slotOf[r.value.mac] = r.slot
					continue
				}
				st.set(slotKey("static_name_", r.slot), "")
				st.set(slotKey("static_mac_", r.slot), "")
				st.set(slotKey("static_ip_", r.slot), "")
			}
			save := func(n int, r reservation) {
				st.set(slotKey("static_ip_", n), r.address)
				st.set(slotKey("static_mac_", n), r.mac)
				st.set(slotKey("static_name_", n), r.name)
				st.set("static_enable0", "1")
			}
			var saved []reservation
			// Edits, then adds.
			for _, r := range want {
				n, ok := slotOf[r.mac]
				if !ok {
					continue
				}
				if st.get(slotKey("static_ip_", n)) != r.address || st.get(slotKey("static_name_", n)) != r.name {
					save(n, r)
					saved = append(saved, r)
				}
			}
			for _, r := range want {
				if _, ok := slotOf[r.mac]; ok {
					continue
				}
				slot := -1
				for n := range staticSlots {
					if k := slotKey("static_mac_", n); st.has(k) && st.get(k) == "" {
						slot = n
						break
					}
				}
				if slot < 0 {
					return nil, fmt.Errorf("the router has no free reservation slot for %s: it holds at most %d", r.mac, staticSlots)
				}
				save(slot, r)
				saved = append(saved, r)
			}
			if err := checkReservations(p, saved); err != nil {
				return nil, err
			}
			changes := st.changes()
			if len(changes) == 0 {
				return nil, nil
			}
			return []client.Write{{Changes: changes, Wait: 5 * time.Second}}, nil
		},
	}
}

// checkReservations makes examine_settings's checks that need the router's
// LAN and leases, of the reservations a save writes: each address inside
// lan_ip/lan_mask, not lan_ip, and not leased to another MAC. The add form
// also refuses a MAC or host name that a current lease has, which the page's
// edit of that lease takes; this resource takes them too.
func checkReservations(p pages, saved []reservation) error {
	var leases [][]any
	if p.rod(ipDistributionPage, "dump_dhcp_leases", &leases) != nil {
		leases = nil
	}
	lan := p.value(ipDistributionPage, "lan_ip")
	for _, r := range saved {
		a, err := parseIPv4(r.address)
		if err != nil {
			return err
		}
		if r.address == lan {
			return fmt.Errorf("%s is the router's own address", r.address)
		}
		if !inLAN(p, ipDistributionPage, a) {
			return fmt.Errorf("%s is outside the LAN, %s/%s", r.address, lan, p.value(ipDistributionPage, "lan_mask"))
		}
		for _, l := range leases {
			if len(l) < 3 {
				continue
			}
			ip, _ := l[1].(string)
			mac, _ := l[2].(string)
			if ip == r.address && !strings.EqualFold(mac, r.mac) {
				return fmt.Errorf("%s is leased to another device, %s", r.address, mac)
			}
		}
	}
	return nil
}
