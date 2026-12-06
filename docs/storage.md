# Storage and restore

**TL;DR:** Postgres and Redis each have one PVC on the `premium-zrs` StorageClass: zone-redundant Premium SSD through the Azure Disk CSI driver, encrypted at rest with platform-managed keys. ZRS lets a disk follow its pod to another zone, which P9-09 showed in 43 s. An hourly CronJob snapshots the Postgres disk and keeps the newest six. `make restore-drill` passed on the live cluster on 20 November 2026. Disks and snapshots go with the cluster each evening, so these are same-day recovery points, not a backup.

## How the PVCs are backed

| | Postgres | Redis |
| --- | --- | --- |
| Workload | StatefulSet `postgres`, one replica | StatefulSet `redis`, one replica, AOF on (`appendonly yes`) |
| PVC | `data-postgres-0`, 20Gi | `data-redis-0`, 10Gi |
| StorageClass | `premium-zrs` | `premium-zrs` |
| Snapshots | Hourly, newest six kept | None |

The [`premium-zrs`](../k8s/storage/README.md#the-storageclass) class is the cluster default:

| Setting | Value | Why |
| --- | --- | --- |
| `skuName` | `Premium_ZRS` | Premium SSD, as the brief asks. A ZRS disk attaches in any zone, so the pod can move zones |
| `volumeBindingMode` | `WaitForFirstConsumer` | The disk is created once the pod is scheduled, so no PVC provisions an unused disk |
| `allowVolumeExpansion` | `true` | A PVC can grow without recreating the StatefulSet |
| `reclaimPolicy` | `Delete` | The disks live in the node resource group, which goes with the cluster each evening |
| Encryption | Platform-managed keys | No Disk Encryption Set |

**Encryption.** Every managed disk is encrypted at rest with AES-256. Azure creates, stores and rotates the key. A customer-managed key through a Disk Encryption Set would add a key, an identity, two role grants and wiring on the cluster and the StorageClass, for disks that live eight hours. A disabled key would also stop the nodes and volumes. Encryption at host is the cheap upgrade if a later card needs the VM host cache covered ([Disk encryption](architecture-decisions.md#disk-encryption)).

**Zones.** A ZRS disk is copied synchronously across the three zones, so when the pod moves, the disk detaches and attaches to the new node. An LRS disk would pin the pod to one zone and leave it `Pending` if that zone went down. ZRS costs about $9.58 a month for the Postgres disk against $6.39 for LRS ([Zones: ZRS against LRS](../k8s/data/README.md#zones-zrs-against-lrs)). In [P9-09](drills.md#p9-09-test-zone-failure-and-pod-rescheduling) the only user node in uksouth-2 was cordoned and both data pods deleted. They came back on a uksouth-1 node with their data: Postgres 43 s from delete to Ready, Redis 35 s. ZRS protects the disk, not the service. One replica still means downtime while the pod moves.

**The nightly destroy.** `make down` deletes the node resource group, with every PVC disk and snapshot in it. Postgres starts empty each morning by choice, and the migration Job builds the schema ([The nightly destroy](../k8s/data/README.md#the-nightly-destroy)).

## Snapshots

The [`csi-azuredisk-vsc`](../k8s/storage/README.md#the-volumesnapshotclass) VolumeSnapshotClass takes incremental snapshots, about $0.053 per GB a month on changed blocks. Deleting a VolumeSnapshot deletes the Azure snapshot. AKS ships no class, so ours is in Git.

The `postgres-snapshot` CronJob in `data` snapshots `data-postgres-0` every hour on the hour and keeps the newest six ready snapshots ([Scheduled snapshots](../k8s/backup/README.md#scheduled-snapshots-p5-07)):

| Setting | Value | Why |
| --- | --- | --- |
| Schedule | `0 * * * *`, UTC | About eight recovery points in a working day. A restore loses at most an hour |
| Retention | Newest six ready snapshots, by count | Counting can't empty the list if the schedule stops, and broken snapshots can't push good ones out |
| Failures | The run deletes its own snapshot | A snapshot not ready within 10 minutes is deleted and the job fails without pruning |
| Rights | Create, get, list, watch and delete VolumeSnapshots in `data` | No `pods/exec`, so the job can't run commands in Postgres |

A snapshot is crash-consistent. `PGDATA` and the WAL share the disk, so a restore is an ordinary crash recovery that replays the WAL, and every committed transaction is there. The schedule ran on the live cluster on 20 November 2026: the 17:00 UTC run created `data-postgres-0-20261120-170001`, ready 14 s later. Three manual runs with the retention at two pruned the oldest ([#61](https://github.com/tahmidachoudhury/aks-v2-platform/issues/61)).

Redis has no snapshots. It holds only api-gateway's rate-limit counters, which expire within their window.

## Restore procedure

The runbook is [k8s/backup/README.md](../k8s/backup/README.md). The commands below are copied from it. If the two differ, the runbook wins.

### Restore drill (tested)

Needs the Postgres StatefulSet running in `data` with `postgres-0` ready, and `jq` on your PATH. Run from the repo root:

```bash
make restore-drill
```

It takes about five minutes. [`restore-drill.sh`](../k8s/backup/restore-drill.sh) does this:

1. Deletes anything a killed run left behind: the `postgres-restore` pod, PVC and VolumeSnapshot, and the `restore_drill` table.
2. In `postgres-0`, creates the table `restore_drill`, inserts a `before-<time>` marker, then runs `CHECKPOINT`.
3. Creates the VolumeSnapshot `postgres-restore` of `data-postgres-0` and waits for `readyToUse: true`.
4. Inserts an `after-<time>` marker in `postgres-0`. The snapshot was cut before this, so the restore must not contain it.
5. Creates the PVC `postgres-restore` from the snapshot, with the snapshot's `restoreSize` (20Gi) and the source PVC's class (`premium-zrs`).
6. Starts the pod `postgres-restore` from the StatefulSet's own pod template, with the new PVC as its `data` volume, so the drill can't drift from the StatefulSet.
7. Waits for the pod and `pg_isready`, prints Postgres's recovery lines and lists the markers in the restored database.
8. Passes if the `before` marker is there and the `after` marker isn't. Then cleans up on exit, pass or fail.

On the live cluster on 20 November 2026 ([#60](https://github.com/tahmidachoudhury/aks-v2-platform/issues/60)), Postgres replayed the WAL as a normal crash recovery. The drill printed `PASS: the restore has before-... and not after-...`, then cleaned up.

### In-place restore (not yet run live)

This replaces the live Postgres disk with a snapshot. It uses the snapshot-to-PVC path the drill proves, but has not been run on the live cluster. Warning: it deletes the current disk, and the apps get errors until Postgres is back. Set the snapshot to restore, from `k get volumesnapshot`:

```bash
k() { kubectl --context aks-v2-platform -n data "$@"; }
SNAP=data-postgres-0-20261121-090000
```

Stop the schedule, and take the label off the snapshot being restored, so the CronJob's pruning can't delete it partway through:

```bash
k patch cronjob postgres-snapshot -p '{"spec":{"suspend":true}}'
k label volumesnapshot "$SNAP" app.kubernetes.io/managed-by-
```

Snapshot the current state. Deleting the PVC deletes the disk, and this snapshot is the way back:

```bash
k create job --from=cronjob/postgres-snapshot pre-restore
k wait --for=condition=complete job/pre-restore --timeout=15m
```

Stop Postgres and delete its PVC:

```bash
k scale statefulset postgres --replicas=0
k wait --for=delete pod/postgres-0 --timeout=5m
k delete pvc data-postgres-0
```

Create the PVC under the StatefulSet's name before scaling back up. If the StatefulSet starts first, it creates an empty PVC from its template, and Postgres would initialise a new database:

```bash
k apply -f - <<EOF
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: data-postgres-0
spec:
  accessModes: ["ReadWriteOnce"]
  storageClassName: premium-zrs
  resources:
    requests:
      storage: 20Gi
  dataSource:
    apiGroup: snapshot.storage.k8s.io
    kind: VolumeSnapshot
    name: $SNAP
EOF
k scale statefulset postgres --replicas=1
k wait --for=condition=Ready pod/postgres-0 --timeout=10m
k logs postgres-0 | grep -E 'not properly shut down|redo|ready to accept connections'
```

Expect the same recovery lines as the drill. Then check the data, resume the schedule, and delete the `pre-restore` job:

```bash
k exec postgres-0 -- sh -c 'psql -U "${POSTGRES_USER:-postgres}" -d "${POSTGRES_DB:-${POSTGRES_USER:-postgres}}" -c "\dt"'
k patch cronjob postgres-snapshot -p '{"spec":{"suspend":false}}'
k delete job pre-restore --ignore-not-found
```

The StatefulSet must keep the default `persistentVolumeClaimRetentionPolicy` (`Retain`). With `whenScaled: Delete`, any scale-down deletes the PVC.

A restore loses every write since the snapshot. Use it as a last resort after a bad migration or a mistake during the day ([Database migrations](architecture-decisions.md#database-migrations)).

## Trade-offs

- Nothing survives the evening destroy. A restore goes back at most to that morning ([Volume snapshots](architecture-decisions.md#volume-snapshots)).
- Keeping snapshots across days needs a `resourceGroup` on the VolumeSnapshotClass and pruning outside the cluster, or Azure Backup for AKS at about $12 per protected namespace a month.
- A production team would use Flexible Server's point-in-time restore, or Azure Backup for AKS with a vault-tier copy.
