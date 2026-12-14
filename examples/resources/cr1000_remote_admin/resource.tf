# The web interface stays off the WAN; pings are answered over IPv6 only.
resource "cr1000_remote_admin" "this" {
  https_ipv4              = false
  https_ipv6              = false
  wan_ipv4_icmp_echo      = false
  wan_ipv4_udp_traceroute = false
  wan_ipv6_icmp_echo      = true
  wan_ipv6_udp_traceroute = false
}
