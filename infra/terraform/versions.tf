terraform {
  required_version = ">= 1.6"
  required_providers {
    # Épinglé sur la branche 0.8 : la 0.9 a réécrit tout le schéma (libvirt_domain calqué sur le XML).
    # Migration possible plus tard, voir https://github.com/dmacvicar/terraform-provider-libvirt/releases
    libvirt = {
      source  = "dmacvicar/libvirt"
      version = "~> 0.8.3"
    }
    local = {
      source  = "hashicorp/local"
      version = "~> 2.5"
    }
  }
}

provider "libvirt" {
  # Depuis le serveur : qemu:///system. Depuis un poste : qemu+ssh://florian@serveur/system
  uri = var.libvirt_uri
}
