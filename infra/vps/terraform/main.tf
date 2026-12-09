# VPS de sonde externe : il voit le site comme un visiteur, de l'extérieur de la maison.
# Aucun port entrant à part SSH (clé uniquement) ; tout le reste sort (sonde, remote write, alertes).
# OVHcloud n'accorde pas de security groups sur Ext-Net (quota 0) : le filtrage est fait
# par nftables sur la VM (voir cloud-init).

resource "openstack_compute_keypair_v2" "probe" {
  name       = var.name
  public_key = var.ssh_public_key
}

resource "openstack_compute_instance_v2" "probe" {
  name        = var.name
  flavor_name = var.flavor
  image_name  = var.image
  key_pair    = openstack_compute_keypair_v2.probe.name

  network {
    name = var.external_network
  }

  # cloud-init installe Docker et récupère infra/vps ; les secrets (.env) sont posés
  # ensuite par SSH, jamais dans les user-data (lisibles via l'API de métadonnées).
  user_data = templatefile("${path.module}/cloud-init.yaml.tftpl", {
    repo_url = var.repo_url
    domain   = var.domain
  })

  lifecycle {
    ignore_changes = [user_data, image_name]
  }
}

output "ipv4" {
  value = openstack_compute_instance_v2.probe.access_ip_v4
}
