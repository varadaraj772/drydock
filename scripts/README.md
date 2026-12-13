# Scripts

`scripts/install.sh` arrives in Milestone 3. It will:

- support Debian and Ubuntu on `amd64` and `arm64`
- verify ports 80 and 443 are available
- install Docker Engine when missing
- add a 2 GB swapfile when total RAM is below 2 GB
- download static `caddy` and `drydock` release binaries with SHA-256 checks
- configure `caddy.service` with a Unix socket Admin API and `--resume`
- configure `drydockd.service`
- print a one-time setup URL (`http://<VPS_IP>:8080/setup?token=...`)

No script in this repository interpolates untrusted input into a shell
command. Arguments are passed as explicit arrays.
