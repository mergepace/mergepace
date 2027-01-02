# The worker in a container

The easiest safe place for a worker: a container with the `mergepace` CLI, `git`, a shell and the common build tools, where the agents run as separate users that can't read the worker's keys. It runs with Docker or Podman on any machine that keeps it running (a VM, a home server), and on container services whose volumes start empty or whose instances are replaced at any time, such as Google Cloud Run (see [Run it on Cloud Run](#run-it-on-cloud-run)).

Design: [docs/design/launch](design/launch/README.md), "The agents you need, set up in one step", part 3 "A ready container".

## Start it

On the repository's **Agents** page, press **Add an agent**, pick what the agents do, then **Make the line to copy**. When the server has a worker image (below), the line to copy is:

```sh
docker run -d --name mergepace-worker --restart unless-stopped -v mergepace-worker:/home/worker <image> --code BCDF-GHJK
```

Run it on the machine, then press **Approve** on the screen when it asks. That's all: the container

1. runs `mergepace setup` with the code, so the keys and the screen's choices are saved in the volume `mergepace-worker`;
2. installs your agent's command-line tool into the same volume (the agent adapter's own install command, from the vendor's official source), in the background;
3. starts the worker (`mergepace work`). Until the agent is signed in, the worker waits with its slots marked "agent not signed in" and Mergepace offers it nothing.

Then **sign your agent in once for each role** you picked. The agents run as `mpagent-builder`, `mpagent-reviewer` and `mpagent-planner`, and each keeps its own sign-in:

```sh
docker exec -it -u mpagent-builder -w /home/worker/agents/mpagent-builder mergepace-worker <your agent's sign-in command>
docker exec -it -u mpagent-reviewer -w /home/worker/agents/mpagent-reviewer mergepace-worker <your agent's sign-in command>
docker exec -it -u mpagent-planner -w /home/worker/agents/mpagent-planner mergepace-worker <your agent's sign-in command>
```

You don't need to look up the sign-in command: until the agent is signed in, `docker logs mergepace-worker` gives these lines whole, with your agent's command in them, ready to copy, only for the agent users not signed in yet. The worker checks again every minute and takes work once the agent is ready.

**If the code fails** (wrong, expired, not approved in time, or Mergepace couldn't be reached), the container says so in `docker logs mergepace-worker` and waits: it sends each code only once, so restarts can't use up the server's tries for your address. Press **Add an agent** for a new line, then run `docker rm -f mergepace-worker` and the new line.

**Without a server image** the screen gives the install line instead ([worker.md](worker.md#set-up-with-one-line)); the container choice is hidden.

## Restarts and updates

- The container restarts by itself (`--restart unless-stopped`) and when the machine starts, if Docker does.
- A restart with the keys in the volume starts the worker and doesn't send the code again, so after `docker rm -f mergepace-worker` the same line is safe to run again.
- **When the keys expire** (after 90 days, see [worker.md](worker.md#what-the-key-can-do)), the worker stops, and the container says so in `docker logs mergepace-worker` and waits; it doesn't send the old code again. Press **Add an agent** for a new line, then run `docker rm -f mergepace-worker` and the new line. The volume keeps the agent's tool and sign-ins.
- The keys, the settings, the agent's tool and its sign-ins all live in the volume. A new image keeps them all: pull the newer image, run `docker rm -f mergepace-worker`, then the same line with that image. For the steps, see [How to upgrade workers](guide/how-to/upgrade.md).
- **A newer agent user, such as `mpagent-planner`, gets its home by itself.** A volume keeps the files it started with, so one made by an older image has no home for an agent user added later: a newer image makes any missing home when it starts and says so in `docker logs mergepace-worker`. Just sign the new agent in once (the next lines there give the command).
- To update the agent's tool, run its install command in the container: `docker exec mergepace-worker sh -c '<install command>'` (`mergepace work --print` shows it, "Install: …").
- To set it up again from the start: `docker rm -f mergepace-worker && docker volume rm mergepace-worker`, then make a new line on the Agents page. To cancel its keys on the server too, run `docker exec mergepace-worker mergepace logout` first (with `--role builder`, `--role reviewer` or `--role planner` for each key it has).

## Run it on Cloud Run

On Google Cloud Run the worker runs without a machine of yours: one instance, always on, that Google restarts or replaces when it needs to. A replaced instance starts on an empty disk, so it takes its keys from Google's Secret Manager and your agent's API key instead of a sign-in. You need the Google Cloud CLI signed in (`gcloud auth login`) and Docker on the same machine. Cloud Run pulls images only from Artifact Registry in your project (or Container Registry) and Docker Hub; a worker image elsewhere, such as `ghcr.io/acme/mergepace-worker`, has to be copied to Artifact Registry first. You don't need to know that up front: the script checks before it saves anything, and when the image is elsewhere it stops and gives the lines that copy it, with your project and region filled in, for example:

```sh
gcloud artifacts repositories create mergepace --repository-format=docker --location us-central1 --project acme-project
gcloud auth configure-docker us-central1-docker.pkg.dev
docker tag ghcr.io/acme/mergepace-worker:latest us-central1-docker.pkg.dev/acme-project/mergepace/mergepace-worker:latest
docker push us-central1-docker.pkg.dev/acme-project/mergepace/mergepace-worker:latest
IMAGE=us-central1-docker.pkg.dev/acme-project/mergepace/mergepace-worker:latest bash cloud-run.sh
```

1. **Start the worker here once.** On the repository's **Agents** page, press **Add an agent** and run the line it gives on your machine, then press **Approve**, as in [Start it](#start-it). This makes the worker's keys; you don't need to sign the agent in.
2. **Move it to Cloud Run.** On the same machine:

   ```sh
   docker exec mergepace-worker cat /usr/local/share/mergepace/cloud-run.sh > cloud-run.sh
   bash cloud-run.sh
   ```

   It asks for your agent's API key once (it isn't shown; or set the variable `mergepace work --print` names, such as `ANTHROPIC_API_KEY`, before running it), then:
   - saves the worker's keys and the API key in Secret Manager (`mergepace-worker-keys` and `mergepace-worker-agent-key`), never on a command line;
   - makes an account for the worker that may read only those two secrets;
   - runs the same image as the Cloud Run worker pool `mergepace-worker`: one instance with 2 CPUs and 4 GiB, its CPU always on, since the worker waits for work rather than answering requests (the pay-per-request mode in [hosting.md](hosting.md) is for the server, not the worker);
   - removes the container on your machine, so the same keys never run twice.

   The project, region, size, image and names have good defaults; to change one, set it in front, for example `REGION=europe-west1 CPU=1 MEMORY=2Gi bash cloud-run.sh` (the script's first lines list them).

   The script uses gcloud's Cloud Run worker pools, which may need gcloud's beta commands: if they're missing, it stops before saving anything and says to run `gcloud components install beta`. A new worker account takes a few seconds to reach Google Cloud, so the script tries giving it the secrets again for up to half a minute.

On each start the instance installs the agent's tool, then starts the worker. Its lines are in the Google Cloud console under Cloud Run, Worker pools, `mergepace-worker`, Logs.

**Cost:** an instance always on costs roughly US$115 a month with 2 CPUs and 4 GiB, or US$60 with 1 CPU and 2 GiB (Cloud Run's always-on prices in `us-central1`; check Google's pricing page for your region). Secret Manager costs a few cents.

**When the keys expire** (after 90 days), the instance says so in its logs and waits. Make a new line on the Agents page, start it on your machine as in step 1, and run `bash cloud-run.sh` again: it saves the new keys and starts the worker again.

**Other container services** take the same steps: run the image with the keys from `mergepace-entrypoint --print-keys` (as `cloud-run.sh` saves them) mounted as a file from the service's secret store, `MERGEPACE_KEYS_FILE` set to the file's path, and the agent's API key in its variable. The file must be closed to the agent users: mount it in `/etc/mergepace-worker`, which only the worker can open, or let only the worker read it. A file the agent users could read, a missing file or one the worker can't read isn't used: the container says what to do and starts as it would without it. An empty volume is filled as in the image when the container starts, and the logs say so in one line.

## With Docker Compose

Save this as `compose.yaml` in an empty folder. It has the same settings as the `docker run` line (one named volume, nothing else mounted):

```yaml
# The Mergepace worker with Docker Compose (docs/worker-container.md).
#
# First start, with the code from Mergepace's Team screen ("Add an agent"):
#
#   MERGEPACE_WORKER_IMAGE=<your image> MERGEPACE_CODE=BCDF-GHJK docker compose up -d
#
# Later starts need no code: the keys are in the volume.
#
#   MERGEPACE_WORKER_IMAGE=<your image> docker compose up -d
#
# The same settings as the docker run line: one named volume, no host
# folders, no Docker socket.
services:
  worker:
    image: ${MERGEPACE_WORKER_IMAGE:?set MERGEPACE_WORKER_IMAGE to the worker image, e.g. ghcr.io/acme/mergepace-worker:latest}
    container_name: mergepace-worker
    restart: unless-stopped
    command: ["--code", "${MERGEPACE_CODE:-}"]
    volumes:
      - mergepace-worker:/home/worker

volumes:
  mergepace-worker:
    name: mergepace-worker
```

Then, in that folder:

```sh
MERGEPACE_WORKER_IMAGE=<image> MERGEPACE_CODE=BCDF-GHJK docker compose up -d
```

Later starts need no code: leave `MERGEPACE_CODE` out. The volume is the same `mergepace-worker` as the `docker run` line's, so you can switch between them.

## What's in the image

- The `mergepace` CLI from your own server's `/download`, checked against `/download/SHA256SUMS`, so the worker matches the server's version.
- `git`, `sh` and `bash`, `curl`, the common build tools (`make`, a C compiler, Python, Node.js and `npm`).
- The user `worker` (ID 1000), who runs the worker. Its home `/home/worker` is the volume: the keys and settings in `~/.config/mergepace`, open only to `worker`; the agent's tool in `~/.local`, which the agents may run but not change.
- The agent users `mpagent-builder` (1001), `mpagent-reviewer` (1002) and `mpagent-planner` (1003), made with `mergepace setup --agent-user mpagent --worker worker` ([worker.md](worker.md#agents-that-cant-read-the-workers-keys)). Their homes are in the volume under `/home/worker/agents`, each open only to its own user. The worker checks at start that they can't open its keys.
- `/usr/local/sbin/mergepace-agent-homes`, owned by root, which makes any agent home missing from the volume when the container starts, and a sudo rule (`/etc/sudoers.d/mergepace-agent-homes`) that lets `worker` run exactly it, with no arguments. It makes only what's missing, never changes what's already there, and works only inside `/home/worker/agents`, which only root may change.
- No agent tool: their licenses and updates are the vendor's, so the container installs it on first start.
- `/etc/mergepace-worker`, open only to `worker`, where a container service mounts the worker's keys from its secret store, and `/usr/local/share/mergepace/cloud-run.sh`, the script that [runs it on Cloud Run](#run-it-on-cloud-run).

## Keep it contained

- **Mount nothing from the machine** but the named volume. Never mount your home folder: the agents could read and change anything in it.
- **Never mount the Docker socket** (`/var/run/docker.sock`): whoever can use it controls the whole machine.
- Run it as it is: as non-root users, without `--privileged` or extra capabilities.

## Limit the network (optional)

**Without a limit, the container can reach any address**, like any program on the machine: the agent's own settings can't limit the network. To limit it, allow only:

- your git host (its own docs list the addresses for git and its API);
- your Mergepace server (its `MERGEPACE_URL`);
- your agent's vendor (its own docs list the addresses its tool uses);
- the package registries your projects build with and the agent's tool installs from (for example `registry.npmjs.org`, `proxy.golang.org`, `pypi.org`).

Two common ways: a firewall rule on the machine (or the cloud's network rules) for the container's traffic, or an outgoing proxy with an allow list (`-e HTTPS_PROXY=http://<proxy>:<port>` on the `docker run` line; `git`, `npm` and most agents follow it).

## Build the image (for whoever runs the server)

Until Mergepace publishes an image, build it from your server and push it to any registry the machines can pull from:

```sh
docker build --build-arg MERGEPACE_URL=https://mergepace.example.com -t ghcr.io/acme/mergepace-worker:latest deploy/worker
docker push ghcr.io/acme/mergepace-worker:latest
```

- `MERGEPACE_URL` is your server's `https` address (the one people use, as `MERGEPACE_PUBLIC_URL`). The image downloads the CLI from it and the worker connects to it.
- Optional: `--build-arg MERGEPACE_SUMS=<hash>`, the hash on the `sums=` line of the script the server serves at `/install` (the install line on the Agents page checks that script), so the build also proves the list of builds is that one.
- The server must have a build for the image's machine (`linux-amd64` or `linux-arm64`): see [worker.md](worker.md#install).
- Rebuild and push the image when you update the server.

Then set `MERGEPACE_WORKER_IMAGE` on the server (e.g. `MERGEPACE_WORKER_IMAGE=ghcr.io/acme/mergepace-worker:latest`; on Cloud Run, see "Changing a setting" in [hosting.md](hosting.md#good-to-know)) and restart it: **Add an agent** now gives the `docker run` line first, with the install line folded under "Without a container". A value that isn't an image name stops the server at start with what to fix. If the registry is private, each machine signs in to it once (`docker login`).
