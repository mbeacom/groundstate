terraform {
  cloud {
    organization = "contoso"

    workspaces {
      tags = { app = "payments" }
    }
  }
}
