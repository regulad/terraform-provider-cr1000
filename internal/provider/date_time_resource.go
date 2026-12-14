// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Date & Time page (System > Date & Time, chunk 7415) edits cgi_ntp.js's
// ntp_time_zone (with ntp_zone_name), ntp_enable and ntp_server_idx. Every
// save is its saveButton: action ui_ntp_schedule, no action_params, waiting
// 6 s, then a reload of the whole page [7415@13437]. The Time Zone select and
// the Automatic Time Update switch save the moment they change, each on its
// own [7415@11877], [7415@8483]; the NTP servers save with their Apply
// button [7415@14690]. So each of the three is its own request here, in the
// page's order. Setting the clock by hand (ApplyClockSet, the same action
// with the date as action_params) is an action, not a setting, and is left
// out.
const ntpPage = "ntp"

// timeZones maps the Time Zone select's labels, in snake case, to the POSIX
// strings it stores in ntp_time_zone [7415@7359]. central_time stores the
// rule the page has, which is Mexico's former one (DST from the first Sunday
// of April to the last of October), not the United States'.
var timeZones = map[string]string{
	"greenwich_mean_time": "GMT0BST,M3.5.0/1,M10.5.0",
	"eastern_time":        "EST5EDT,M3.2.0,M11.1.0",
	"central_time":        "CST6CDT,M4.1.0,M10.5.0",
	"mountain_time":       "MST7MDT,M3.2.0,M11.1.0",
	"arizona_time":        "MST7",
	"pacific_time":        "PST8PDT,M3.2.0,M11.1.0",
	"alaska_time":         "AKST9AKDT,M3.2.0,M11.1.0",
	"hawaii_time":         "HST10",
}

// timeZoneNames is the map saveButton sets ntp_zone_name from, by the POSIX
// string [7415@13437].
var timeZoneNames = map[string]string{
	"GMT0BST,M3.5.0/1,M10.5.0": "Europe/London",
	"EST5EDT,M3.2.0,M11.1.0":   "America/New_York",
	"CST6CDT,M4.1.0,M10.5.0":   "America/Mexico_City",
	"MST7MDT,M3.2.0,M11.1.0":   "America/Denver",
	"MST7":                     "America/Phoenix",
	"PST8PDT,M3.2.0,M11.1.0":   "America/Los_Angeles",
	"AKST9AKDT,M3.2.0,M11.1.0": "America/Juneau",
	"HST10":                    "Pacific/Honolulu",
}

// The NTP servers the page hides: the first entry of ntp_server_idx when it
// is ntpHiddenFirst, and the last when it is ntpHiddenLast [7415@16757].
const (
	ntpHiddenFirst = "0.north-america.pool.ntp.org"
	ntpHiddenLast  = "1.north-america.pool.ntp.org"
)

// ntpServerPattern is the NTP server inputs' check [7415@14831].
var ntpServerPattern = regexp.MustCompile(`(?i)^[0-9A-Z*][0-9A-Z.\-*]+[0-9A-Z*]$`)

// ntpServers splits ntp_server_idx as the page loads it: the hidden first and
// last entries, kept as they are, and the servers between, which the page
// shows to edit. Empty entries are dropped, as the page's save drops them.
func ntpServers(list string) (head, shown, tail []string) {
	entries := strings.Split(list, "|")
	for i, e := range entries {
		switch {
		case i == 0 && e == ntpHiddenFirst:
			head = append(head, e)
		case i == len(entries)-1 && e == ntpHiddenLast:
			tail = append(tail, e)
		case e != "":
			shown = append(shown, e)
		}
	}
	return head, shown, tail
}

type dateTimeModel struct {
	ID              types.String `tfsdk:"id"`
	TimeZone        types.String `tfsdk:"time_zone"`
	AutomaticUpdate types.Bool   `tfsdk:"automatic_update"`
	TimeServers     types.List   `tfsdk:"time_servers"`
}

// NewDateTimeResource returns `cr1000_date_time`.
func NewDateTimeResource() resource.Resource {
	return &singleton[dateTimeModel]{
		name:  "date_time",
		what:  "the date and time settings",
		pages: []string{ntpPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's time zone and NTP servers, as System > Date & Time sets them. The router " +
				"has one set: creating this resource adopts it, and destroying it changes nothing. Setting the clock by " +
				"hand is an action, not a setting, and is left out.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"time_zone": storedString("The time zone (`ntp_time_zone`, with `ntp_zone_name` written as the page writes it): "+
					quoted(enumNames(timeZones))+". `central_time` is the page's, whose daylight saving time runs from the "+
					"first Sunday of April to the last Sunday of October.",
					stringvalidator.OneOf(enumNames(timeZones)...)),
				"automatic_update": storedBool("Whether the router sets its clock from the NTP servers (`ntp_enable`)."),
				"time_servers": storedStringList("The NTP servers the page lists to edit, in order (`ntp_server_idx`). "+
					"The page hides a first entry of `"+ntpHiddenFirst+"` and a last entry of `"+ntpHiddenLast+"`; "+
					"those stay as the router has them, around these. At least 3, as the page's three inputs must all "+
					"be filled; each a host name or address of letters, digits, `.`, `-` and `*`, unique. The router "+
					"takes as many in all, hidden ones included, as its `gnMaxNtpTimeServer` says (5).",
					listvalidator.SizeAtLeast(3),
					listvalidator.UniqueValues(),
					listvalidator.ValueStringsAre(stringvalidator.RegexMatches(ntpServerPattern,
						"must be a host name or address: letters, digits, `.`, `-` and `*`, not starting or ending with `.` or `-`"))),
			},
		},
		read: func(p pages, prior *dateTimeModel) (*dateTimeModel, error) {
			servers := types.ListNull(types.StringType)
			if p.has(ntpPage, "ntp_server_idx") {
				_, shown, _ := ntpServers(p.value(ntpPage, "ntp_server_idx"))
				elems := make([]attr.Value, len(shown))
				for i, s := range shown {
					elems[i] = types.StringValue(s)
				}
				servers = types.ListValueMust(types.StringType, elems)
			}
			return &dateTimeModel{
				ID:              keepID(prior.ID),
				TimeZone:        p.enumValue(ntpPage, "ntp_time_zone", timeZones),
				AutomaticUpdate: p.flagValue(ntpPage, "ntp_enable"),
				TimeServers:     servers,
			}, nil
		},
		writes: func(p pages, plan, _, _ *dateTimeModel) ([]client.Write, error) {
			c := newChanges(p)
			var ws []client.Write
			// saveButton sets ntp_zone_name from the zone in every save; it is
			// sent with the first, and left out after when the router has it.
			zone := p.value(ntpPage, "ntp_time_zone")
			if known(plan.TimeZone) {
				zone = plan.TimeZone.ValueString()
				if stored, ok := timeZones[zone]; ok {
					zone = stored
				}
			}
			zoneNamePending := true
			add := func() {
				if c.empty() {
					return
				}
				if name, ok := timeZoneNames[zone]; ok && zoneNamePending && p.has(ntpPage, "ntp_zone_name") {
					c.set(ntpPage, "ntp_zone_name", name)
				}
				zoneNamePending = false
				ws = append(ws, client.Write{Action: "ui_ntp_schedule", Changes: c.list(), Wait: 6 * time.Second})
			}

			c.enum(ntpPage, "ntp_time_zone", plan.TimeZone, timeZones)
			add()
			c.flag(ntpPage, "ntp_enable", plan.AutomaticUpdate)
			add()
			if known(plan.TimeServers) {
				list, err := ntpServerList(p, plan.TimeServers)
				if err != nil {
					return nil, err
				}
				c.set(ntpPage, "ntp_server_idx", list)
				add()
			}
			return ws, nil
		},
	}
}

// ntpServerList is ntp_server_idx with planned in place of the servers the
// page shows: the hidden first and last entries kept around them, as the
// page's ApplyNtpServer keeps them. The page replaces each shown entry in its
// place and inserts new ones before the last entry; with the hidden last
// entry present, as the router keeps it, that is the same list.
func ntpServerList(p pages, planned types.List) (string, error) {
	var want []string
	if diags := planned.ElementsAs(context.Background(), &want, false); diags.HasError() {
		return "", fmt.Errorf("reading the planned NTP servers: %v", diags)
	}
	head, _, tail := ntpServers(p.value(ntpPage, "ntp_server_idx"))
	list := slices.Concat(head, want, tail)
	// A server the page would hide where it lands wouldn't read back.
	if _, shown, _ := ntpServers(strings.Join(list, "|")); !slices.Equal(shown, want) {
		return "", fmt.Errorf("the page hides %s as the first NTP server and %s as the last: "+
			"put them elsewhere in time_servers, or leave them out", ntpHiddenFirst, ntpHiddenLast)
	}
	var limit json.RawMessage
	if p.rod(ntpPage, "gnMaxNtpTimeServer", &limit) == nil {
		if n, err := strconv.Atoi(strings.Trim(string(limit), `"`)); err == nil && n > 0 && len(list) > n {
			return "", fmt.Errorf("the router takes %d NTP servers in all, and time_servers with the %d the page "+
				"hides makes %d", n, len(head)+len(tail), len(list))
		}
	}
	return strings.Join(list, "|"), nil
}
