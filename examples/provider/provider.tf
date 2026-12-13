terraform {
  required_providers {
    cr1000 = {
      source = "regulad/cr1000"
    }
  }
}

# The password is read from CR1000_PASSWORD.
provider "cr1000" {
  url = "https://192.168.1.1"
}
