# The Mergepace worker in a container (docs/worker-container.md).
#
# Build it from your own Mergepace server, which serves the CLI:
#
#   docker build --build-arg MERGEPACE_URL=https://mergepace.example.com -t <registry>/mergepace-worker:latest deploy/worker
#   docker push <registry>/mergepace-worker:latest
#
# then set MERGEPACE_WORKER_IMAGE=<registry>/mergepace-worker:latest on the
# server: "Add agents" then gives the docker run line for it.
#
# The worker runs as "worker"; the agents run as mpagent-builder,
# mpagent-reviewer and mpagent-planner, who can't read the worker's keys
# (mergepace setup --agent-user). Agent CLIs aren't baked in: the
# entrypoint installs the worker's agent into the volume on first start.
FROM debian:13-slim

# Git, a shell, the common build tools, and Node.js and npm (most agent
# CLIs install with npm). tini reaps stray processes and passes docker
# stop on to its child only (no -g): the worker, or the entrypoint while it
# waits for setup, which passes the stop on once and waits until the
# worker has given its task back. A second SIGTERM would make the worker
# quit at once, so the stop must reach it exactly once. The worker stops
# the agents itself (they run in their own process groups).
RUN apt-get update \
	&& apt-get install -y --no-install-recommends \
		bash ca-certificates curl git openssh-client sudo tini \
		build-essential make python3 nodejs npm unzip xz-utils procps jq \
	&& rm -rf /var/lib/apt/lists/*

# The server to download the CLI from, and the one the worker uses. Rebuild
# the image when you update the server, so the worker matches it.
ARG MERGEPACE_URL=""
# Optional: the SHA-256 of the server's /download/SHA256SUMS, as its /install
# script has it (the sums= line), so the build proves the list of builds is
# the one the server's own install line checks.
ARG MERGEPACE_SUMS=""

# http://localhost is accepted only for trying the image on the server's own
# machine with docker run --network host; anywhere else, use https.
RUN set -eu; \
	server=${MERGEPACE_URL%/}; \
	case "$server" in \
	https://*) ;; \
	http://localhost:* | http://127.0.0.1:* | http://localhost | http://127.0.0.1) ;; \
	*) echo "Build with --build-arg MERGEPACE_URL=https://<your Mergepace server>." >&2; exit 1 ;; \
	esac; \
	arch=$(dpkg --print-architecture); \
	case "$arch" in amd64 | arm64) ;; *) echo "There's no Mergepace build for $arch." >&2; exit 1 ;; esac; \
	name="mergepace-linux-$arch"; \
	tmp=$(mktemp -d); \
	curl -fsSL "$server/download/SHA256SUMS" -o "$tmp/SHA256SUMS"; \
	if [ -n "$MERGEPACE_SUMS" ]; then \
		echo "$MERGEPACE_SUMS  $tmp/SHA256SUMS" | sha256sum -c - \
			|| { echo "The list of builds isn't the one the Agents screen showed: nothing was installed." >&2; exit 1; }; \
	fi; \
	want=$(awk -v f="$name" '$2 == f { print $1 }' "$tmp/SHA256SUMS"); \
	[ -n "$want" ] || { echo "$server has no build for linux-$arch: add $name next to the server's program (docs/worker.md, Install)." >&2; exit 1; }; \
	curl -fsSL "$server/download/$name" -o "$tmp/$name"; \
	echo "$want  $tmp/$name" | sha256sum -c - \
		|| { echo "The download of $name is damaged or changed: nothing was installed." >&2; exit 1; }; \
	install -m 755 "$tmp/$name" /usr/local/bin/mergepace; \
	rm -rf "$tmp"

ENV MERGEPACE_URL=${MERGEPACE_URL}

# The worker's user, and the agents as separate users who can't read its
# keys: mpagent-builder, mpagent-reviewer and mpagent-planner (fixed IDs,
# so a newer image finds its files in the volume). The worker's home is
# the volume (docker run -v mergepace-worker:/home/worker): keys and settings in
# ~/.config/mergepace (only the worker can open it), the agent CLI in
# ~/.local (the agents may run it, not change it), and each agent user's
# home, with the agent's own sign-in, under ~/agents, open only to that
# user. 711: the agents can reach their homes and the agent CLI through
# it, but can't list it.
RUN groupadd --gid 1000 worker \
	&& useradd --uid 1000 --gid 1000 --create-home --home-dir /home/worker --shell /bin/sh worker \
	&& chmod 711 /home/worker \
	&& install -d -o worker -g worker -m 700 /home/worker/.config /home/worker/.config/mergepace /home/worker/.cache \
	&& install -d -o worker -g worker -m 755 /home/worker/.local /home/worker/.local/bin \
	&& install -d -o root -g root -m 755 /home/worker/agents \
	&& for r in builder:1001 reviewer:1002 planner:1003; do \
		u="mpagent-${r%:*}"; id="${r#*:}"; \
		groupadd --gid "$id" "$u" \
		&& useradd --uid "$id" --gid "$id" --create-home --home-dir "/home/worker/agents/$u" --shell /bin/sh "$u" \
		&& chmod 700 "/home/worker/agents/$u" || exit 1; \
	done

# A volume keeps the files it started with, so one made by an older image
# has no home for a newer agent user. The entrypoint runs this root-owned
# script at start to make any missing one; the worker may run exactly it,
# with no arguments ("" in the sudo rule).
COPY --chmod=755 agent-homes.sh /usr/local/sbin/mergepace-agent-homes

# mergepace setup --agent-user, run once as root for the worker's account
# (--worker): the root-owned runner, the sudo rule and /etc/mergepace. Then
# sudo's PATH gets the agent CLI's folder, and the worker may run
# mergepace-agent-homes.
RUN mergepace setup --agent-user mpagent --worker worker \
	&& printf 'Defaults secure_path="/home/worker/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"\n' > /etc/sudoers.d/mergepace-path \
	&& chmod 440 /etc/sudoers.d/mergepace-path \
	&& printf 'worker ALL=(root) NOPASSWD: /usr/local/sbin/mergepace-agent-homes ""\n' > /etc/sudoers.d/mergepace-agent-homes \
	&& chmod 440 /etc/sudoers.d/mergepace-agent-homes \
	&& chown root:root /usr/local/sbin/mergepace-agent-homes \
	&& visudo -c

COPY --chmod=755 entrypoint.sh /usr/local/bin/mergepace-entrypoint

# Where a container service mounts the worker's keys from its secret store
# (MERGEPACE_KEYS_FILE=/etc/mergepace-worker/keys/keys.json): only the
# worker can open the folder, so the agent users can't reach the file in
# it. The script that runs the worker on Cloud Run comes with the image, so
# no copy of the repository is needed (docs/worker-container.md).
RUN install -d -o worker -g worker -m 700 /etc/mergepace-worker
COPY --chmod=644 cloud-run.sh /usr/local/share/mergepace/cloud-run.sh

# The agent CLI installs into ~/.local, which the agents can run.
# MERGEPACE_CONTAINER is the container's name in the docker run line, so
# the worker gives whole docker exec lines (e.g. to sign the agent in).
ENV MERGEPACE_CONTAINER=mergepace-worker \
	PATH=/home/worker/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
	NPM_CONFIG_PREFIX=/home/worker/.local

USER worker
WORKDIR /home/worker
VOLUME /home/worker
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/mergepace-entrypoint"]
