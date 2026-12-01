# Move a running agent to another server

An agent is in the middle of a task on server A. Its workspace is saved in full (files, memory, running processes) to object storage, and server A is lost. Server B, starting with an empty disk, brings the workspace back from the bucket: the same workspace ID and the same process, with everything it had in memory, carrying on from the step it was on.

`agent.py` stands in for the agent. It works through 120 steps and keeps what it learns only in memory, so the checksum it logs at each step continues correctly only if that memory survived the move.

```
1. Server A: an agent starts a 120-step task in its workspace
workspace ws_408753862de063ca, on server A:
pid 17 step 13 notes-in-memory 13 checksum 18543

2. Server A saves it mid-task: files, memory and the running process
full save sv_91ffe6a9dd1a5a29 in 0.34 s; copying it to object storage...
in the bucket (3.56 s after the save started).

3. Server A is lost: engine killed, its data folder wiped
ls: cannot access '/var/lib/cairn-move-demo': No such file or directory

4. Server B, empty data folder, same bucket: the workspace comes back under its own ID
ws_408753862de063ca
resumed on server B in 1.76 s

5. The same agent process carries on where it was, its memory intact
pid 17 step 18 notes-in-memory 18 checksum 76634
pid 17 step 19 notes-in-memory 19 checksum 7887
pid 17 step 20 notes-in-memory 20 checksum 6142
```

(Two arm64 VMs on one laptop, SeaweedFS as the bucket. The first save of a template also uploads the template itself, once: 138 MB here. Each save after that carries only the workspace's memory and changed files, about 11 MB for this one.)

## Run it

You need two Linux servers and an S3-compatible bucket both can reach.

1. On each server, install gVisor and the host settings with [`deploy/host-setup.sh`](../../deploy/host-setup.sh), and put `cairnd`, `cairn` and `cairn-init` from a release's linux archive in `/usr/local/bin`.
2. From a machine that can SSH to both as root:

   ```sh
   A=root@server-a B=root@server-b \
   STORE='s3://my-bucket/cairn?endpoint=https://s3.example.com&region=us-east-1' \
   AWS_ACCESS_KEY_ID=... AWS_SECRET_ACCESS_KEY=... \
   ./move.sh
   ```

`move.sh` runs its own engines on `127.0.0.1:7600` with their data in `/var/lib/cairn-move-demo`; "losing" server A kills that engine and deletes that folder, nothing else. The options are at the top of the script.

## By hand

The same steps, one server at a time. Both engines use the same save store:

```sh
# server A
cairnd --save-store "$STORE" &
cairn template pull python python:3.12-slim
WS=$(cairn create --template python)
cairn put $WS agent.py /root/agent.py
cairn exec $WS -- sh -c 'nohup python3 /root/agent.py >/dev/null 2>&1 &'
cairn save $WS --full
cairn saves $WS            # wait for UPLOADED: yes
# ...server A is lost

# server B, after server A's claim on the workspace has run out (--lease-ttl, 2 minutes by default)
cairnd --save-store "$STORE" &
cairn resume --adopt SAVE  # the save ID from server A
cairn exec $WS -- tail -n 3 /root/progress.log
```

## What carries over, and what doesn't

- Files, memory, running processes, and connections inside the workspace (loopback, Unix sockets) come back as they were.
- Connections to the outside world do not: the far end sees them drop. Agents and tools should retry their network calls.
- Server B needs the gVisor release that made the save ([docs/compatibility.md](../../docs/compatibility.md)) and the same CPU architecture. Moves between different CPU models of one architecture are not tested yet.
- While server A's engine is alive it keeps its claim on the workspace, and no other server can adopt it. Adopting works only once that claim has run out (`cairnd --lease-ttl`), so two servers never run the same workspace at once. Their clocks must agree to well within the lease.
