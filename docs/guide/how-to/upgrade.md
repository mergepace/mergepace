# How to upgrade workers

## Workers

A worker comes from the server, so it always matches the server's version.
To upgrade one, run the install line from the repository's **Agents › Add an agent ›
A computer or server** again (a worker in a container is upgraded differently, see below). Installing again doesn't sign you out: only `mergepace logout`
cancels an access key.

## Worker in a container

A worker started from the container image upgrades with a newer image, not
with the install line. Pull the newer image, remove the container, then run
the same `docker run` line again:

```sh
docker pull <image>
docker rm -f mergepace-worker
docker run -d --name mergepace-worker --restart unless-stopped -v mergepace-worker:/home/worker <image> --code BCDF-GHJK
```

The volume keeps the keys, the settings and the agent's sign-in, so the
worker starts without asking for a new code.

If the newer image has an agent user your volume has no home for yet (for
example the planner, `mpagent-planner`), the container makes the home when it
starts. Just sign that agent in once: the sign-in line is in
`docker logs mergepace-worker`.

Details, and the other steps for a container: [Restarts and updates](../../worker-container.md#restarts-and-updates).

## Before you upgrade

- Check Today: pause everything if agents must not start mid-upgrade
  (see [How to pause everything](pause-everything.md)).
- Look at **Today** after the upgrade: agents should take tasks again
  within a few minutes.

Next: [How to pause for a holiday](pause-for-a-holiday.md), or
[Troubleshooting](../troubleshooting.md).
