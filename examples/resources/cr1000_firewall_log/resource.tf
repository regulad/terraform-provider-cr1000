resource "cr1000_firewall_log" "this" {
  accepted_incoming              = false
  accepted_outgoing              = false
  blocked_all                    = false
  blocked_winnuke                = true
  blocked_multicast_broadcast    = true
  blocked_echo_chargen           = true
  blocked_defragmentation_error  = true
  blocked_icmp_redirect          = true
  blocked_icmp_multicast         = true
  blocked_fragments              = true
  blocked_illegal_options        = true
  blocked_icmp_flood             = true
  blocked_syn_flood              = true
  blocked_udp_flood              = true
  remote_administration_attempts = false
  connection_states              = false
}
