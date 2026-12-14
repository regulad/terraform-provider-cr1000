## 0.4.0 (December 14, 2026)

FEATURES:

* **`cr1000-pinholes`:** A command, and a container image at `ghcr.io/regulad/cr1000-pinholes`, that moves the router's IPv6 pinholes into its current delegated prefix between applies, keeping each address's subnet ID and interface ID, as `cr1000_pinholes` composes them.

## 0.3.0 (December 14, 2026)

BREAKING CHANGES:

* **`cr1000_ipv6`:** `delegated_prefix` and `current_lan_prefix` are removed, as they kept the delegated prefix in state; `cr1000_pinholes` composes addresses in the prefix itself.

FEATURES:

* **`cr1000_pinholes`:** A pinhole names its host by `internal_subnet_id` and `internal_interface_id`, which the provider composes with the router's delegated prefix at each apply, so that the plan after a change moves the pinhole, which the router itself never does. A literal `internal_address` inside the delegated prefix is refused.

## 0.2.0 (December 14, 2026)

FEATURES:

* **`cr1000_ipv6`:** The read-only `delegated_prefix` and `current_lan_prefix` report the prefixes the router holds and advertises, so that a configuration can build LAN hosts' GUAs that follow a delegated prefix as it changes.

## 0.1.0 (December 14, 2026)

FEATURES:

* **New resource:** `cr1000_access_controls`
* **New resource:** `cr1000_coax`
* **New resource:** `cr1000_date_time`
* **New resource:** `cr1000_device`
* **New resource:** `cr1000_dhcp`
* **New resource:** `cr1000_dhcp_reservations`
* **New resource:** `cr1000_dmz`
* **New resource:** `cr1000_dns`
* **New resource:** `cr1000_dynamic_dns`
* **New resource:** `cr1000_ethernet`
* **New resource:** `cr1000_firewall`
* **New resource:** `cr1000_firewall_log`
* **New resource:** `cr1000_ipv6`
* **New resource:** `cr1000_lan`
* **New resource:** `cr1000_led`
* **New resource:** `cr1000_network_objects`
* **New resource:** `cr1000_parental_controls`
* **New resource:** `cr1000_pinholes`
* **New resource:** `cr1000_port_forwards`
* **New resource:** `cr1000_port_triggers`
* **New resource:** `cr1000_remote_admin`
* **New resource:** `cr1000_routing`
* **New resource:** `cr1000_schedules`
* **New resource:** `cr1000_services`
* **New resource:** `cr1000_static_nat`
* **New resource:** `cr1000_system`
* **New resource:** `cr1000_upnp`
* **New resource:** `cr1000_wan`
* **New resource:** `cr1000_wifi`
* **New resource:** `cr1000_wifi_guest`
* **New resource:** `cr1000_wifi_iot`
* **New resource:** `cr1000_wifi_qos`
* **New resource:** `cr1000_wifi_radio`
* **New resource:** `cr1000_wifi_wps`
