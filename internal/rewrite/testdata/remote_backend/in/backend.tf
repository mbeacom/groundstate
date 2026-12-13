terraform {
  backend "remote" {
    hostname     = "app.terraform.io"
    organization = "contoso"

    workspaces {
      name = "payments-core-prod"
    }
  }
}
