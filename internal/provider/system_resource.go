// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/regulad/terraform-provider-cr1000/internal/client"
)

// The System Settings page (System > System Settings, chunk 917) edits
// cgi_ui_admin.js's sys_hostName, sys_domainName (with old_domainName),
// sys_location, user_userPass, http_maxFailTimes, auto_refresh_monitor,
// sys_lannopwd (stored inverted: "1" means no password prompt on the LAN),
// warn_before_save, session_timeout, session_max, https_port (with
// https_remote_ipv4_port and https_remote_ipv6_port written alike),
// sys_logEnable, sys_logLevel, sys_logIP, security_logLevel, security_logIP
// and wan_dhcp_timeout [917@17115].
//
// Its save [917@19484] is a chain of six apply_abstract.cgi requests, each
// sent once the one before has waited, each carrying the same changed keys
// [917@24296]: dnsmasq_restart, ui_firewall, syslog_ng_refresh_restart and
// ui_lan, waiting 5 s each, ui_reload_owl_config, waiting 2 s, and then
// ui_system_res when a new password is written, else ui_system_p, waiting
// 5 s. Only the sixth carries user_userPass, the router's ArcMD5 of the new
// password [917@24655]. After the sixth the page signs out if the session
// lifetime changed; the provider signs out after every apply anyway. The
// read-back after the chain happens in the session that sent it, so a new
// password doesn't fail the apply that writes it.
const uiAdminPage = "ui_admin"

// systemLocations are the Location select's options [917@18545]: an empty
// sys_location shows, and saves, as Other.
var systemLocations = slices.Concat([]string{"Other"}, rooms, []string{"Kids Bedroom"})

// logLevels are the remote notify level selects' options [917@25044].
var logLevels = map[string]string{"none": "", "error": "error", "warning": "warn", "information": "info"}

var (
	// hostNamePattern is the page's host name check [917@19629].
	hostNamePattern = regexp.MustCompile(`^[0-9a-zA-Z_-]{1,63}$`)
	// domainPattern is the page's domain check, without its leading (?!://),
	// which nothing the rest admits could match; domainLabels bounds each
	// label to 63 characters, as the page does too.
	domainPattern = regexp.MustCompile(`^([a-zA-Z0-9_-]+\.)*[a-zA-Z0-9][a-zA-Z0-9_-]+\.[a-zA-Z]{2,11}$`)
	domainLabels  = regexp.MustCompile(`^[^.]{1,63}(\.[^.]{1,63})*$`)
	// trimmedPassword is a password the page's trim() leaves as it is.
	trimmedPassword = regexp.MustCompile(`(?s)^\S.*\S$`)
)

// The six requests of the page's save, in order, before the last's action.
var systemChain = []struct {
	action string
	wait   time.Duration
}{
	{"dnsmasq_restart", 5 * time.Second},
	{"ui_firewall", 5 * time.Second},
	{"syslog_ng_refresh_restart", 5 * time.Second},
	{"ui_lan", 5 * time.Second},
	{"ui_reload_owl_config", 2 * time.Second},
}

type systemModel struct {
	ID                        types.String `tfsdk:"id"`
	HostName                  types.String `tfsdk:"host_name"`
	DomainName                types.String `tfsdk:"domain_name"`
	Location                  types.String `tfsdk:"location"`
	UnsuccessfulLoginAttempts types.Int64  `tfsdk:"unsuccessful_login_attempts"`
	AutoRefresh               types.Bool   `tfsdk:"auto_refresh"`
	LANPasswordPrompt         types.Bool   `tfsdk:"lan_password_prompt"`
	WarnBeforeChanges         types.Bool   `tfsdk:"warn_before_changes"`
	SessionLifetimeSeconds    types.Int64  `tfsdk:"session_lifetime_seconds"`
	ConcurrentSessions        types.Int64  `tfsdk:"concurrent_sessions"`
	HTTPSPort                 types.Int64  `tfsdk:"https_port"`
	SystemLogging             types.Bool   `tfsdk:"system_logging"`
	RemoteSystemLogLevel      types.String `tfsdk:"remote_system_log_level"`
	RemoteSystemLogHost       types.String `tfsdk:"remote_system_log_host"`
	RemoteSecurityLogLevel    types.String `tfsdk:"remote_security_log_level"`
	RemoteSecurityLogHost     types.String `tfsdk:"remote_security_log_host"`
	DHCPTimeoutSeconds        types.Int64  `tfsdk:"dhcp_timeout_seconds"`
	AdminPasswordWO           types.String `tfsdk:"admin_password_wo"`
	AdminPasswordWOVersion    types.Int64  `tfsdk:"admin_password_wo_version"`
}

// logHostValidators are the remote host inputs' check: an IPv4 address, not
// 0.0.0.0, or empty, as the router keeps it without a level.
func logHostValidators() []validator.String {
	return []validator.String{
		stringvalidator.Any(
			stringvalidator.LengthAtMost(0),
			stringvalidator.All(
				stringvalidator.RegexMatches(ipv4Address, "must be an IPv4 address"),
				stringvalidator.NoneOf("0.0.0.0"),
			),
		),
	}
}

// NewSystemResource returns `cr1000_system`.
func NewSystemResource() resource.Resource {
	return &singleton[systemModel]{
		name:  "system",
		what:  "the system settings",
		pages: []string{uiAdminPage},
		schema: schema.Schema{
			MarkdownDescription: "The router's own settings, as System > System Settings sets them: its names, its " +
				"administrator password, sessions, the web interface's port and remote logging. The router has one " +
				"set: creating this resource adopts it, and destroying it changes nothing. Each change is sent as the " +
				"page sends it, in six requests that restart dnsmasq, the firewall, syslog-ng and the LAN " +
				"configuration, about 27 seconds in all.",
			Attributes: map[string]schema.Attribute{
				"id": idAttribute(),
				"host_name": storedString("The router's host name (`sys_hostName`): 1 to 63 letters, digits, `-` and `_`.",
					stringvalidator.RegexMatches(hostNamePattern, "must be 1 to 63 letters, digits, `-` and `_`")),
				"domain_name": storedString("The LAN's local domain (`sys_domainName`, with `old_domainName` written as the "+
					"page writes it: the previous domain when it changes, else empty). Labels of letters, digits, `-` and "+
					"`_`, of at most 63 characters, the last of 2 to 11 letters; 253 characters at most.",
					stringvalidator.LengthAtMost(253),
					stringvalidator.RegexMatches(domainPattern, "must be a domain name whose last label is 2 to 11 letters"),
					stringvalidator.RegexMatches(domainLabels, "must have labels of at most 63 characters")),
				"location": storedString("Where the router is (`sys_location`): "+quoted(systemLocations)+". The page "+
					"shows an empty location as `Other`, and saves it so; so does this attribute.",
					stringvalidator.OneOf(systemLocations...)),
				"unsuccessful_login_attempts": storedInt64("Wrong passwords after which sign-in locks (`http_maxFailTimes`), 1 to 99.",
					int64validator.Between(1, 99)),
				"auto_refresh": storedBool("Whether the web interface's monitoring pages refresh themselves (`auto_refresh_monitor`)."),
				"lan_password_prompt": storedBool("Whether the web interface asks for the password when reached from the " +
					"LAN (`sys_lannopwd`, stored inverted: `1` means no prompt)."),
				"warn_before_changes": storedBool("Whether the web interface warns before it saves a change (`warn_before_save`)."),
				"session_lifetime_seconds": storedInt64("Seconds after which an idle session ends (`session_timeout`), "+
					"60 to 7200. Changing it signs the web interface's user out, as the page does.",
					int64validator.Between(60, 7200)),
				"concurrent_sessions": storedInt64("How many sessions may be signed in at once (`session_max`), 1 to 10. "+
					"Left as the router has it unless set. At 1, the provider can't sign in while the web interface is "+
					"signed in elsewhere.",
					int64validator.Between(1, 10)),
				"https_port": storedInt64("The web interface's HTTPS port, which remote administration uses too "+
					"(`https_port`, with `https_remote_ipv4_port` and `https_remote_ipv6_port` written alike), 1 to "+
					"65535. Changing it may move the web interface the provider reaches: give the provider's `url` the "+
					"new port.",
					int64validator.Between(1, 65535)),
				"system_logging": storedBool("Whether the router keeps a system log (`sys_logEnable`)."),
				"remote_system_log_level": storedString("The least severe system log messages sent to the remote host "+
					"(`sys_logLevel`): "+quoted(enumNames(logLevels))+".",
					stringvalidator.OneOf(enumNames(logLevels)...)),
				"remote_system_log_host": storedString("The IPv4 address system log messages are sent to (`sys_logIP`), "+
					"required with a level and written only with one, as the page writes it; empty for none.",
					logHostValidators()...),
				"remote_security_log_level": storedString("The least severe security log messages sent to the remote host "+
					"(`security_logLevel`): "+quoted(enumNames(logLevels))+".",
					stringvalidator.OneOf(enumNames(logLevels)...)),
				"remote_security_log_host": storedString("The IPv4 address security log messages are sent to "+
					"(`security_logIP`), required with a level and written only with one; empty for none.",
					logHostValidators()...),
				"dhcp_timeout_seconds": storedInt64("Seconds the WAN's DHCP client waits for an answer (`wan_dhcp_timeout`), 30 to 65535.",
					int64validator.Between(30, 65535)),
				"admin_password_wo": writeOnlyString("admin_password_wo", "The administrator password (`user_userPass`), "+
					"written as the page writes it: the router's ArcMD5 of it, in the last of the six requests. 8 "+
					"characters or more, without leading or trailing whitespace, which the page would trim. Once it "+
					"changes, the provider's `password` no longer signs in: give the provider the new password before "+
					"the next plan. Applying the change reads the settings back in the session it changed them "+
					"in, so it doesn't fail on it.",
					stringvalidator.LengthAtLeast(8),
					stringvalidator.RegexMatches(trimmedPassword, "must not start or end with whitespace, which the page trims")),
				"admin_password_wo_version": versionAttribute("admin_password_wo"),
			},
		},
		validate: func(config *systemModel, diags *diag.Diagnostics) {
			for _, log := range []struct {
				level, host types.String
				at          string
			}{
				{config.RemoteSystemLogLevel, config.RemoteSystemLogHost, "remote_system_log_host"},
				{config.RemoteSecurityLogLevel, config.RemoteSecurityLogHost, "remote_security_log_host"},
			} {
				if known(log.level) && log.level.ValueString() != "none" && known(log.host) && log.host.ValueString() == "" {
					diags.AddAttributeError(path.Root(log.at), "Missing remote log host",
						"The page requires a host with a remote log level other than none.")
				}
			}
		},
		read: func(p pages, prior *systemModel) (*systemModel, error) {
			m := &systemModel{
				ID:                     keepID(prior.ID),
				HostName:               p.stringValue(uiAdminPage, "sys_hostName"),
				DomainName:             p.stringValue(uiAdminPage, "sys_domainName"),
				Location:               p.stringValue(uiAdminPage, "sys_location"),
				AutoRefresh:            p.flagValue(uiAdminPage, "auto_refresh_monitor"),
				LANPasswordPrompt:      p.invertedValue(uiAdminPage, "sys_lannopwd"),
				WarnBeforeChanges:      p.flagValue(uiAdminPage, "warn_before_save"),
				SystemLogging:          p.flagValue(uiAdminPage, "sys_logEnable"),
				RemoteSystemLogLevel:   p.enumValue(uiAdminPage, "sys_logLevel", logLevels),
				RemoteSystemLogHost:    p.stringValue(uiAdminPage, "sys_logIP"),
				RemoteSecurityLogLevel: p.enumValue(uiAdminPage, "security_logLevel", logLevels),
				RemoteSecurityLogHost:  p.stringValue(uiAdminPage, "security_logIP"),
				AdminPasswordWOVersion: prior.AdminPasswordWOVersion,
			}
			if m.Location.ValueString() == "" && !m.Location.IsNull() {
				m.Location = types.StringValue("Other")
			}
			for _, f := range []struct {
				key string
				to  *types.Int64
			}{
				{"http_maxFailTimes", &m.UnsuccessfulLoginAttempts},
				{"session_timeout", &m.SessionLifetimeSeconds},
				{"session_max", &m.ConcurrentSessions},
				{"https_port", &m.HTTPSPort},
				{"wan_dhcp_timeout", &m.DHCPTimeoutSeconds},
			} {
				v, err := p.int64Value(uiAdminPage, f.key)
				if err != nil {
					return nil, err
				}
				*f.to = v
			}
			return m, nil
		},
		writes: func(p pages, plan, state, config *systemModel) ([]client.Write, error) {
			c := newChanges(p)
			c.int64(uiAdminPage, "http_maxFailTimes", plan.UnsuccessfulLoginAttempts)
			c.str(uiAdminPage, "sys_hostName", plan.HostName)
			c.str(uiAdminPage, "sys_domainName", plan.DomainName)
			c.str(uiAdminPage, "sys_location", plan.Location)
			c.flag(uiAdminPage, "auto_refresh_monitor", plan.AutoRefresh)
			c.inverted(uiAdminPage, "sys_lannopwd", plan.LANPasswordPrompt)
			c.flag(uiAdminPage, "warn_before_save", plan.WarnBeforeChanges)
			c.int64(uiAdminPage, "session_timeout", plan.SessionLifetimeSeconds)
			c.int64(uiAdminPage, "session_max", plan.ConcurrentSessions)
			for _, key := range []string{"https_port", "https_remote_ipv4_port", "https_remote_ipv6_port"} {
				c.int64(uiAdminPage, key, plan.HTTPSPort)
			}
			c.flag(uiAdminPage, "sys_logEnable", plan.SystemLogging)
			for _, log := range []struct {
				levelKey, hostKey, what string
				level, host             types.String
			}{
				{"sys_logLevel", "sys_logIP", "system", plan.RemoteSystemLogLevel, plan.RemoteSystemLogHost},
				{"security_logLevel", "security_logIP", "security", plan.RemoteSecurityLogLevel, plan.RemoteSecurityLogHost},
			} {
				c.enum(uiAdminPage, log.levelKey, log.level, logLevels)
				level := p.value(uiAdminPage, log.levelKey)
				if known(log.level) {
					level = logLevels[log.level.ValueString()]
				}
				host := p.value(uiAdminPage, log.hostKey)
				if known(log.host) {
					host = log.host.ValueString()
				}
				if level == "" {
					// The page writes the host only with a level.
					if host != p.value(uiAdminPage, log.hostKey) {
						return nil, fmt.Errorf("the page writes the remote %s log host only with a level: set "+
							"remote_%s_log_level, or leave the host as the router has it", log.what, log.what)
					}
					continue
				}
				if !ipv4Address.MatchString(host) || host == "0.0.0.0" {
					return nil, fmt.Errorf("remote %s logging at a level needs an IPv4 address other than 0.0.0.0 "+
						"for remote_%s_log_host, as the page requires", log.what, log.what)
				}
				c.set(uiAdminPage, log.hostKey, host)
			}
			c.int64(uiAdminPage, "wan_dhcp_timeout", plan.DHCPTimeoutSeconds)

			var stateVersion types.Int64
			if state != nil {
				stateVersion = state.AdminPasswordWOVersion
			}
			var password *client.Change
			if writeOnlyDue(config.AdminPasswordWO, plan.AdminPasswordWOVersion, stateVersion, state == nil) {
				hash := client.AdminPasswordHash(config.AdminPasswordWO.ValueString())
				// An unchanged password isn't rewritten.
				if !p.has(uiAdminPage, "user_userPass") || p.value(uiAdminPage, "user_userPass") != hash {
					password = &client.Change{Page: uiAdminPage, Key: "user_userPass", Value: hash}
				}
			}
			if c.empty() && password == nil {
				return nil, nil
			}
			if p.has(uiAdminPage, "old_domainName") {
				old := ""
				if c.changed("sys_domainName") {
					old = p.value(uiAdminPage, "sys_domainName")
				}
				c.set(uiAdminPage, "old_domainName", old)
			}
			changes := c.list()
			ws := make([]client.Write, 0, len(systemChain)+1)
			for _, step := range systemChain {
				ws = append(ws, client.Write{Action: step.action, Changes: changes, Wait: step.wait})
			}
			last := client.Write{Action: "ui_system_p", Changes: changes, Wait: 5 * time.Second}
			if password != nil {
				last.Action = "ui_system_res"
				last.Changes = append(slices.Clone(changes), *password)
			}
			return append(ws, last), nil
		},
	}
}
