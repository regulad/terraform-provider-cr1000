// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"time"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The Remote Administration page (System > Remote Administration, chunk
// 5800) edits cgi_ui_remote_admin.js's https_ipv4_enable and
// https_ipv6_enable, each written with its twin remote_ipv4_enable or
// remote_ipv6_enable, and wan_ip4_ping, wan_ip6_ping, wan_ip4_traceroute and
// wan_ip6_traceroute, which it stores inverted: "0" allows, "1" blocks
// [5800@11384]. It saves all eight with no action, waiting 5 s, then reloads
// the whole page [5800@11900]. The HTTPS port it shows is System Settings'
// (`cr1000_system`'s https_port).
const remoteAdminPage = "ui_remote_admin"

type remoteAdminModel struct {
	ID                   types.String `tfsdk:"id"`
	HTTPSIPv4            types.Bool   `tfsdk:"https_ipv4"`
	HTTPSIPv6            types.Bool   `tfsdk:"https_ipv6"`
	WANIPv4ICMPEcho      types.Bool   `tfsdk:"wan_ipv4_icmp_echo"`
	WANIPv4UDPTraceroute types.Bool   `tfsdk:"wan_ipv4_udp_traceroute"`
	WANIPv6ICMPEcho      types.Bool   `tfsdk:"wan_ipv6_icmp_echo"`
	WANIPv6UDPTraceroute types.Bool   `tfsdk:"wan_ipv6_udp_traceroute"`
}

// NewRemoteAdminResource returns `cr1000_remote_admin`.
func NewRemoteAdminResource() resource.Resource {
	return &singleton[remoteAdminModel]{
		name:  "remote_admin",
		what:  "the remote administration settings",
		pages: []string{remoteAdminPage},
		schema: schema.Schema{
			MarkdownDescription: "What the router answers on its WAN side, as System > Remote Administration sets it: " +
				"its web interface over HTTPS, pings and traceroute queries. The router has one set: creating this resource " +
				"adopts it, and destroying it changes nothing.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"https_ipv4": storedBool("Whether the web interface answers on the WAN over IPv4, at `cr1000_system`'s " +
					"`https_port` (`https_ipv4_enable`, with `remote_ipv4_enable` written alike). Turning it on exposes " +
					"the web interface to the internet, as the page warns."),
				"https_ipv6": storedBool("Whether the web interface answers on the WAN over IPv6, at `cr1000_system`'s " +
					"`https_port` (`https_ipv6_enable`, with `remote_ipv6_enable` written alike)."),
				"wan_ipv4_icmp_echo": storedBool("Whether the router answers ICMP echo requests (pings and ICMP traceroute " +
					"queries) on the WAN over IPv4 (`wan_ip4_ping`, stored inverted: `0` allows)."),
				"wan_ipv4_udp_traceroute": storedBool("Whether the router answers UDP traceroute queries on the WAN over " +
					"IPv4 (`wan_ip4_traceroute`, stored inverted)."),
				"wan_ipv6_icmp_echo": storedBool("Whether the router answers ICMPv6 echo requests on the WAN over IPv6 " +
					"(`wan_ip6_ping`, stored inverted)."),
				"wan_ipv6_udp_traceroute": storedBool("Whether the router answers UDP traceroute queries on the WAN over " +
					"IPv6 (`wan_ip6_traceroute`, stored inverted)."),
			},
		},
		read: func(p pages, prior *remoteAdminModel) (*remoteAdminModel, error) {
			return &remoteAdminModel{
				ID:                   keepID(prior.ID),
				HTTPSIPv4:            p.flagValue(remoteAdminPage, "https_ipv4_enable"),
				HTTPSIPv6:            p.flagValue(remoteAdminPage, "https_ipv6_enable"),
				WANIPv4ICMPEcho:      p.invertedValue(remoteAdminPage, "wan_ip4_ping"),
				WANIPv4UDPTraceroute: p.invertedValue(remoteAdminPage, "wan_ip4_traceroute"),
				WANIPv6ICMPEcho:      p.invertedValue(remoteAdminPage, "wan_ip6_ping"),
				WANIPv6UDPTraceroute: p.invertedValue(remoteAdminPage, "wan_ip6_traceroute"),
			}, nil
		},
		writes: func(p pages, plan, _, _ *remoteAdminModel) ([]client.Write, error) {
			c := newChanges(p)
			c.flag(remoteAdminPage, "remote_ipv4_enable", plan.HTTPSIPv4)
			c.flag(remoteAdminPage, "remote_ipv6_enable", plan.HTTPSIPv6)
			c.flag(remoteAdminPage, "https_ipv4_enable", plan.HTTPSIPv4)
			c.flag(remoteAdminPage, "https_ipv6_enable", plan.HTTPSIPv6)
			c.inverted(remoteAdminPage, "wan_ip4_ping", plan.WANIPv4ICMPEcho)
			c.inverted(remoteAdminPage, "wan_ip6_ping", plan.WANIPv6ICMPEcho)
			c.inverted(remoteAdminPage, "wan_ip4_traceroute", plan.WANIPv4UDPTraceroute)
			c.inverted(remoteAdminPage, "wan_ip6_traceroute", plan.WANIPv6UDPTraceroute)
			if c.empty() {
				return nil, nil
			}
			return []client.Write{{Changes: c.list(), Wait: 5 * time.Second}}, nil
		},
	}
}
