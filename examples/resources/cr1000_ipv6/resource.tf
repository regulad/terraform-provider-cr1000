resource "cr1000_ipv6" "this" {
  enabled   = true
  wan_mode  = "dhcpv6_pd"
  dns_mode  = "automatic"
  subnet_id = "00"

  lan_mode                     = "stateful"
  lan_pool_start               = "1000"
  lan_pool_end                 = "2000"
  lan_address_lifetime_minutes = 60

  router_advertisement_lifetime_minutes = 15
  allow_wan_echo_requests               = false
}
