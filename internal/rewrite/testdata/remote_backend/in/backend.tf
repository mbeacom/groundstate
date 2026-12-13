terraform {
  backend "remote" {
    hostname     = "app.terraform.io"
    organization = "contoso"

    workspaces {
      prefix = "payments-"
    }
  }
}
