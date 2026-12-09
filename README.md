# Portfolio « en prod »

Le portfolio de Florian Jeandenans, ingénieur systèmes et SRE. Le site tourne sur son propre cluster k3s et affiche l'infrastructure qui le sert, en direct : nœuds, pods, trafic, latence, SLO, dernier déploiement. Un bouton « Casser un pod » évince un pod pour de vrai, et le visiteur regarde Kubernetes le remplacer sans coupure.

## Architecture

```
 visiteur ──HTTPS──▶ Cloudflare ◀──tunnel sortant── cloudflared (×2)
                                                       │
     serveur perso (KVM, ZFS)                          ▼
     ┌───────────────────────────────────────────────────────────┐
     │  k3s-1        k3s-2        k3s-3     (3 VM Debian 13,      │
     │  control-plane + etcd sur chaque nœud  4 vCPU / 8 Go)     │
     │                                                           │
     │  portfolio ×3 (Go)  ──▶ API Kubernetes (pods, éviction)   │
     │        │            ──▶ VictoriaMetrics (PromQL)           │
     │  Argo CD ◀── Git        vmagent, vmalert, Grafana          │
     └───────────────────────────────────────────────────────────┘
 VPS externe : blackbox + vmagent (SLO vu de dehors) + Gatus (alerte si la maison tombe)
```

| Dossier | Rôle |
|---|---|
| `infra/terraform` | Pool, réseau NAT et 3 VM sur l'hyperviseur KVM (provider libvirt 0.8), cloud-init. Génère l'inventaire Ansible. |
| `infra/ansible` | Socle Debian, k3s en HA (etcd embarqué, sans Traefik), bootstrap d'Argo CD et des secrets. |
| `k8s/apps` | « App of apps » Argo CD : tout le reste est déployé depuis Git. |
| `k8s/portfolio` | Deployment (3 réplicas, 1 par nœud), PDB `minAvailable: 2`, RBAC minimal, NetworkPolicy. |
| `k8s/monitoring` | Scrapes VictoriaMetrics, règles SLO (alertes multi-fenêtres sur le budget d'erreur). |
| `k8s/cloudflared` | Tunnel Cloudflare, aucun port ouvert sur la box. |
| `infra/vps` | Sonde externe (docker compose). |
| `app` | Backend Go sans dépendance + site statique (tableau de bord et terminal). |
| `.github/workflows` | Tests, image GHCR, mise à jour du tag dans Git : Argo CD fait le reste. |

### Pourquoi le bouton chaos ne peut pas faire tomber le site

1. Le backend passe par l'**API Eviction**, pas par un `DELETE` : Kubernetes refuse toute éviction qui violerait le PodDisruptionBudget (`minAvailable: 2`).
2. Il refuse aussi si les 3 pods ne sont pas tous prêts (« le cluster se répare déjà »).
3. Limites : 1 incident toutes les 45 s par pod servant, 1 toutes les 90 s par visiteur.
4. Le ServiceAccount ne peut que lister ses pods, en évincer et lister les nœuds.

Pendant l'incident, le navigateur du visiteur interroge `/healthz` toutes les 500 ms et affiche le compte des requêtes réussies : c'est la preuve que la disponibilité tient.

## Déployer

Prérequis sur le poste : Terraform ≥ 1.6, Ansible (ansible-core ≥ 2.16), accès SSH au serveur.

```bash
# 1. VM
cd infra/terraform
cp terraform.tfvars.example terraform.tfvars   # clé SSH, URI libvirt, chemin du pool sur zpool1
terraform init && terraform apply

# 2. Cluster + Argo CD
cd ../ansible
ansible-galaxy collection install -r requirements.yml
ansible-vault create group_vars/vault.yml       # voir vault.yml.example
ansible-playbook site.yml -e @group_vars/vault.yml --ask-vault-pass

# 3. Ensuite : git push. Argo CD déploie portfolio, monitoring et cloudflared.
```

Côté Cloudflare (Zero Trust > Networks > Tunnels) : créer un tunnel, copier son jeton dans le vault, puis déclarer les routes listées en tête de `k8s/cloudflared/deployment.yaml`. Protéger `ingest.` par une application Cloudflare Access avec un service token (utilisé par le VPS).

Secret à créer à la main dans `monitoring` : `alertmanager-config` (destinataire des alertes).

## Développer en local

```bash
cd app && go run .        # mode démo automatique hors cluster, http://localhost:8080
go test ./...
```

La page fonctionne aussi ouverte seule : si l'API ne répond pas, elle bascule en « aperçu simulé ».

## Suppositions à valider

- Domaine `thrallweb.fr` (et l'adresse `florianjeandenans@thrallweb.fr` affichée).
- Dépôt public `github.com/flo2517/portfolio`, image `ghcr.io/flo2517/portfolio`.
- `zpool1` monté sur `/zpool1` ; réseau des VM `192.168.150.0/24` libre sur le serveur.
- Versions à revérifier au moment de l'install : chart `victoria-metrics-k8s-stack`, Argo CD `v3.2.5`, images cloudflared, vmagent, blackbox, Gatus (Renovate les tiendra à jour ensuite).
- Textes des projets « Le Manager », restic et MooseFS : les passages soulignés en pointillés sont à préciser.
