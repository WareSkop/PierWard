# Schnittstelle: Netzwerkverwaltung, IPAM & Compose-Overrides

Dieses Dokument spezifiziert die Erstellung von Containern/Stacks in der Web-UI, die zentrale Netzwerkverwaltung inkl. IP Address Management (**IPAM**) sowie das **Override-Konzept (`compose.yaml` + `compose.pierward.yaml`)** für **Docker** und **Podman**.

---

## 1. Container- & Stack-Erstellung in der Web-UI

In PierWard wird jeder Container — auch ein einzelner Dienst — als Compose-Stack verwaltet. Die Web-UI bietet dafür drei gleichwertige Einstiegswege, die alle in einer sauberen `compose.yaml` münden:

1. **Direkter YAML-Editor:** Schreiben oder Einfügen von `compose.yaml` und `.env` mit Syntax-Highlighting, Schema-Validierung und Portabilitäts-Linter.
2. **Formular-Assistent („Container hinzufügen“):** Geführte Eingabe für Image, Ports, Volumes, Umgebungsvariablen sowie Zuweisung von verwalteten Netzwerken und statischen IP-Adressen. Erzeugt automatisch den passenden Service-Block in `compose.yaml` und die Netzwerkzuweisung in `stack.yaml`.
3. **`docker run`-Konverter (`POST /api/v1/tools/convert-docker-run`):** Wandelt einen `docker run ...`- oder `podman run ...`-Befehl aus Projekt-Dokumentationen direkt in eine strukturierte `compose.yaml` um.

---

## 2. Unterstützte Netzwerk-Typen & Runtime-Regeln

PierWard unterscheidet drei Netzwerk-Treiber, die einheitlich verwaltet werden, aber unterschiedliche Host-Voraussetzungen besitzen:

| Treiber | Einsatzzweck | Docker | Podman (Rootful) | Podman (Rootless) |
| :--- | :--- | :---: | :---: | :---: |
| **`bridge`** | Interne Container-Netze mit eigenem Subnetz (z. B. `172.25.0.0/24`) und optionalen statischen internen IPs | Ja | Ja | Ja (Netavark) |
| **`macvlan`** | Eigene MAC-Adresse und direkte LAN-IP pro Container (z. B. `192.168.1.201`) für Dienste wie Pi-hole/AdGuard | Ja | Ja | **Nein** |
| **`ipvlan`** (L2/L3) | Eigene LAN-IP mit geteilter Host-MAC-Adresse (ideal für WLAN, strenge Switches oder Hypervisoren) | Ja | Ja | **Nein** |

### Wichtige Betriebs- und Sicherheitshinweise
- **Rootful-Zwang für `macvlan` / `ipvlan`:** Da L2/L3-Netze direkt an ein physisches Host-Interface gebunden werden, verweigert PierWard die Zuweisung auf Agents mit `rootless: true` bereits im Pre-Flight-Check.
- **Host-Isolation bei `macvlan`:** Unter Linux kann der Host selbst standardmäßig nicht direkt mit einer `macvlan`-IP seiner eigenen lokalen Container kommunizieren. PierWard weist in der UI darauf hin und zeigt bei Bedarf die Einrichtung eines lokalen `macvlan`-Shim-Interfaces auf dem Host.
- **Kombination in einem Stack:** Ein Service kann gleichzeitig an einem externen `macvlan`/`ipvlan`-Netz (LAN-Erreichbarkeit) und an einem internen `bridge`-Netz (z. B. zur Datenbank) hängen.

---

## 3. Host-Interface-Abstraktion (Portabilität)

Auf verschiedenen Servern heißen physische Netzwerkkarten unterschiedlich (z. B. `eth0` auf Server A, `enp3s0` auf Server B). Damit Stacks trotzdem portabel bleiben, trennt PierWard **logischen Netzwerknamen** und **Agent-Interface-Binding**:

- Der Benutzer wählt im Stack lediglich das logische Netzwerk (z. B. `lan_net`).
- Jeder Agent meldet seine verfügbaren Host-Interfaces via `host.interfaces`.
- Pro Netzwerk hinterlegt der Admin je Agent das jeweilige `parent_interface` (z. B. `agent-a -> eth0`, `agent-b -> enp3s0`).

---

## 4. Zentrales IPAM (IP Address Management)

Um IP-Konflikte zwischen verschiedenen Stacks und Hosts zu vermeiden, verwaltet der Hub ein zentrales IPAM in SQLite (`networks`, `ip_allocations`) und synchronisiert die Netzwerkdefinitionen ins Git (`networks/<name>.yaml`).

### Netzwerk-Schema (YAML / JSON)
```yaml
schema_version: 1
id: "net-lan-01"
name: "lan_net"
driver: "macvlan"               # bridge | macvlan | ipvlan
ipvlan_mode: ""                 # l2 | l3 (nur bei ipvlan)
subnet: "192.168.1.0/24"
gateway: "192.168.1.1"
ip_range: "192.168.1.200/28"    # Reservierter Pool außerhalb des Router-DHCP
vlan_id: null                   # Optional, z. B. 10 -> wird zu eth0.10
internal: false
agent_bindings:
  homeserver-01: "eth0"
  homeserver-02: "enp3s0"
```

### IP-Vergabe & Kollisionsschutz (`ip_allocations`)
- Jede statische IPv4-Zuweisung wird in `ip_allocations` mit `UNIQUE(network_id, ipv4_address)` gespeichert.
- **Auto-Zuweisung:** Wählt der Nutzer *„Nächste freie IP“*, sucht der Hub die erste unbelegte Adresse innerhalb von `ip_range`, die weder vergeben noch das `gateway` ist.
- **Manuelle Reservierung:** Der Hub validiert, dass die gewünschte IP im `subnet` (und optional `ip_range`) liegt und noch keinem anderen Service gehört.
- **Freigabe:** Beim Entfernen eines Stacks oder Aufheben einer Zuweisung wird die IP im IPAM wieder freigegeben.

---

## 5. Compose-Override-Konzept (`compose.yaml` + `compose.pierward.yaml`)

PierWard **verändert niemals maschinell** die handgeschriebene `compose.yaml` des Benutzers, um Kommentare, Formatierung und manuelle Struktur vollständig zu erhalten. Stattdessen werden verwaltete Netzwerk-/IP-Zuweisungen (sowie optionale PierWard-Labels) deterministisch aus `stack.yaml` in eine zweite Datei `compose.pierward.yaml` generiert.

### Aufruf durch den Agent
Beim Deploy und Stop nutzt der Agent beide Dateien in definierter Reihenfolge:

```bash
docker compose -f compose.yaml -f compose.pierward.yaml up -d
# bzw. bei Podman:
podman compose -f compose.yaml -f compose.pierward.yaml up -d
```

Vor jedem Deploy stellt der Agent per `RuntimeAdapter.EnsureNetwork` sicher, dass alle referenzierten externen Netzwerke auf dem Host mit den hinterlegten Subnetz-, Gateway- und `parent_interface`-Parametern existieren.

### Beispiel `compose.pierward.yaml`
```yaml
# Automatisch von PierWard aus stack.yaml generiert — nicht manuell bearbeiten.
services:
  pihole:
    networks:
      lan_net:
        ipv4_address: "192.168.1.201"
      apps_internal:
        ipv4_address: "172.25.0.10"

networks:
  lan_net:
    external: true
  apps_internal:
    external: true
```

### Effektive Vorschau in der Web-UI
Über `GET /api/v1/stacks/{id}/effective-compose` (intern `RuntimeAdapter.RenderEffectiveCompose` mit `compose -f compose.yaml -f compose.pierward.yaml config`) kann der Benutzer jederzeit die vollständig zusammengeführte Compose-Konfiguration inspizieren.

> **Mischbetrieb:** Eigene Netzwerke, die direkt in `compose.yaml` stehen, bleiben vollständig gültig und lassen sich beliebig mit IPAM-verwalteten Netzwerken aus `compose.pierward.yaml` kombinieren.

---

## 6. Migration & Failover mit verwalteten Netzwerken

Vor einer geplanten Migration (`Server A → Server B`) oder einem 1-Klick-Failover prüft der Hub im Pre-Flight-Check zusätzlich zu Architektur und Host-Ports:
1. **Netzwerk-Binding:** Besitzt der Ziel-Agent für jedes zugewiesene logische Netzwerk ein gültiges `agent_binding` (bei `macvlan`/`ipvlan` ein vorhandenes `parent_interface`)?
2. **Driver-Kompatibilität:** Läuft der Ziel-Agent `rootful`, falls `macvlan` oder `ipvlan` verwendet wird?
3. **IP-Validität:** Bleibt die statische IP auf dem Ziel-Agent im selben Subnetz konfliktfrei (bei `macvlan` im selben LAN identisch nutzbar; bei Standortwechsel optionale Neuzuweisung aus dem Ziel-Pool im Migrations-Dialog)?
