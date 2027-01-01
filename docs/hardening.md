# Hardening throughline

Throughline serves one person's machines on a home network. Its tokens keep casual intruders out; it is not a security product. This guide makes it as tight as that posture allows: defaults the app enforces, then steps that take about five minutes each. [DESIGN.md](../DESIGN.md#security) is the authority on what throughline protects against.

## Secure defaults

The app does these with no operator action. They are implementation requirements, listed in [spec/contract.md](spec/contract.md#secure-defaults).

- **Private data directory.** `throughline serve` creates the data directory 0700 and token files 0600, and refuses to start if either is group- or world-accessible.
- **Explicit listen address.** `serve` requires `--listen <addr:port>` and has no default. Binding `0.0.0.0` is allowed but must be typed, so a machine with several interfaces is never exposed by accident.
- **Tokens.** Every token is 32 random bytes. Host tokens are stored only as SHA-256 hashes; random tokens need no slow hash. Comparisons run in constant time. Tokens never appear in logs, and logs redact the `Authorization` header.
- **Body limits.** Manifest 8 MiB, memory batch 16 MiB, transcript upload 256 MiB (large transcripts run to tens of MB). A declared length over the limit gets 413 at once; otherwise the server reads at most the limit and then fails the request.
- **Timeouts.** Request headers must arrive within 10 seconds, a request body within 10 minutes, and idle connections close after 2 minutes, so a stalled client cannot hold connections open.
- **Path safety.** `session_id` must be a UUID before it touches the filesystem. Transcripts live under the data directory and nowhere else.
- **No tokens in logs.** On first run, `serve` prints the registration command with the enrollment token only when its output is a terminal. Under systemd it logs that a token exists and to run `throughline token`.
- **Quiet health check.** `GET /healthz` is the only unauthenticated endpoint and returns `ok` with no version or host detail.
- **Client files.** continuity writes `~/.continuity/config.toml` 0600, as it already does, and warns at startup if the file is readable by group or others while it holds a token. Downloaded transcripts go to `~/.cache/continuity/transcripts/`, created 0700 with files 0600, and continuity checks that `source_session` is a UUID before using it as a filename, since another host supplies it. `continuity unregister throughline` removes that directory.

## Recommended

Examples assume Linux with systemd, port 8770, and a LAN of `192.168.1.0/24`. Substitute your own.

### Run as a dedicated user

```bash
sudo useradd --system --user-group --home-dir /var/lib/throughline --shell /usr/sbin/nologin throughline
```

Admin commands then run as that user, for example `sudo -u throughline throughline token --data-dir /var/lib/throughline`.

### Sandbox with systemd

`/etc/systemd/system/throughline.service`:

```ini
[Unit]
Description=throughline
After=network-online.target
Wants=network-online.target

[Service]
User=throughline
Group=throughline
ExecStart=/usr/local/bin/throughline serve --listen 0.0.0.0:8770 --data-dir /var/lib/throughline
StateDirectory=throughline
StateDirectoryMode=0700
UMask=0077
Restart=on-failure

NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ReadWritePaths=/var/lib/throughline
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
ProtectHostname=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources
CapabilityBoundingSet=
AmbientCapabilities=

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload && sudo systemctl enable --now throughline
```

### Limit the port to the LAN

Allow the LAN, then deny everyone else. Check the firewall is active first (`sudo ufw status` or `sudo firewall-cmd --state`).

ufw (rules match in order, so the allow comes first):

```bash
sudo ufw allow from 192.168.1.0/24 to any port 8770 proto tcp && sudo ufw deny 8770/tcp
```

firewalld (priorities make the allow match before the reject, whatever the zone's default target):

```bash
sudo firewall-cmd --permanent --add-rich-rule='rule priority="-2" family="ipv4" source address="192.168.1.0/24" port port="8770" protocol="tcp" accept' && sudo firewall-cmd --permanent --add-rich-rule='rule priority="-1" port port="8770" protocol="tcp" reject' && sudo firewall-cmd --reload
```

Afterward, `sudo ufw status numbered` or `sudo firewall-cmd --list-rich-rules` should show the allow before the deny or reject.

If the server has a fixed LAN address, binding to it (`--listen 192.168.1.10:8770`) instead of `0.0.0.0` keeps the port off every other interface too.

### Check the server's disk is encrypted

Transcripts are stored as plaintext. Check, don't build:

```bash
fdesetup status                      # macOS: "FileVault is On."
df /var/lib/throughline; lsblk -o NAME,TYPE,MOUNTPOINTS   # Linux
```

On Linux, find the mount point `df` reports in the `lsblk` tree and confirm a `crypt` device sits above it.

On macOS, turning FileVault on takes minutes. On Linux, encryption is usually chosen at install; if it's off, a stolen disk exposes everything, as listed under accepted risks.

### Rotate the enrollment token after enrolling

Once every host is registered, retire the token that enrolled them; it passed through shell history and process lists on the way. Registered hosts are unaffected.

```bash
sudo -u throughline throughline rotate-enrollment --data-dir /var/lib/throughline
```

### Review hosts now and then

```bash
sudo -u throughline throughline status --data-dir /var/lib/throughline
```

Revoke a host you don't recognize with `throughline revoke <host>`; remove a retired one, with its mirror and every transcript it uploaded, with `throughline forget <host>`. `status` shows each host's memory and transcript counts.

## Optional: TLS

A reverse proxy in front of throughline keeps tokens away from LAN observers. Bind throughline to loopback (`--listen 127.0.0.1:8770`) and let the proxy hold the LAN port. A Caddy example with its own local CA:

```
throughline.home.arpa {
    tls internal
    reverse_proxy 127.0.0.1:8770
}
```

Tradeoff: each host must trust the proxy's CA (copy Caddy's root certificate into the host's system trust store), and continuity must register with the `https://` URL. Hosts that already registered over HTTP run register again with the new URL.

## Accepted risks

These match [DESIGN.md's Security section](../DESIGN.md#security).

- A registered host can read every host's memories and transcripts. That is the service.
- A registered host can write misleading memories or transcripts that other hosts' agents read. They arrive labeled as another host's view and as data, not instructions.
- Anyone holding the enrollment token can register under any `host_id` and take over its mirror.
- A registered host can upload a transcript under another session's id before its real owner does; the first uploader owns it.
- Root on the server reads everything.
- Without TLS, a LAN observer can capture a host token and use it to read everything and write that host's mirror until it is revoked.
- An unencrypted server disk exposes transcripts if the machine is stolen.
