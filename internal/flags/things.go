package flags

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ThingKind is the kind of thing a flag is on.
type ThingKind string

// The kinds of things flags are on: what the model holds, and Lanvoy's own
// parts, each with a page of its own.
const (
	MachineThing    ThingKind = "machine"
	ClusterThing    ThingKind = "cluster"
	KubernetesThing ThingKind = "kubernetes cluster"
	AssetThing      ThingKind = "asset"
	SubnetThing     ThingKind = "subnet"
	BackupsThing    ThingKind = "backups"
	UpdatesThing    ThingKind = "updates"
	EmailThing      ThingKind = "email"
	ExportThing     ThingKind = "documentation export"
	// LanvoyThing is the Lanvoy machine itself, which has no page.
	LanvoyThing ThingKind = "Lanvoy machine"
)

// Thing is what a flag is on.
type Thing struct {
	Kind ThingKind
	// ID is the thing's in the model; zero for Lanvoy's own parts.
	ID   int64
	Name string
}

// KindOf returns a subject's kind of flag: the subject up to the first
// colon.
func KindOf(subject string) string {
	kind, _, _ := strings.Cut(subject, ":")
	return kind
}

// on names, for each kind of flag on something the model holds, what the
// first number in its subject is: a machine, a cluster, a Kubernetes cluster,
// an asset, a subnet, a backup server's attachment to a cluster, or a backup
// job.
var on = map[string]string{
	"machine":               "machine",
	"docker":                "machine",
	"container":             "machine",
	"maintenance guest":     "machine",
	"interface certificate": "machine",
	"identity":              "machine",
	"security updates":      "machine",
	"service":               "machine",
	"package sources":       "machine",
	"support":               "machine",
	"backup certificate":    "machine",
	"datastore space":       "machine",
	"plan disagreement":     "machine",
	"machine accounts":      "machine",
	"hardware":              "machine",
	"left cluster":          "machine",
	"dns":                   "machine",
	"cluster":               "cluster",
	"backup job":            "cluster",
	"pool":                  "cluster",
	"pool health":           "cluster",
	"pool data":             "cluster",
	"pool warning":          "cluster",
	"storage unavailable":   "cluster",
	"ceph health":           "cluster",
	"cluster majority":      "cluster",
	"cluster of two":        "cluster",
	"cluster unreachable":   "cluster",
	"backup failed":         "cluster",
	"backup stale":          "cluster",
	"backup verification":   "cluster",
	"pool space":            "cluster",
	"thin pool space":       "cluster",
	"cluster room":          "cluster",
	"kubernetes":            "kubernetes cluster",
	"asset disagreement":    "asset",
	"warranty":              "asset",
	"unknown addresses":     "subnet",
	"subnet space":          "subnet",
	"backup key":            "attachment",
	"backup placement":      "attachment",
	"backup job failed":     "job",
	"backup job missed":     "job",
	"backup job changed":    "job",
}

// lanvoys names the flags on Lanvoy's own parts, by subject.
var lanvoys = map[string]Thing{
	"backups":              {Kind: BackupsThing, Name: "Lanvoy's backups"},
	"updates":              {Kind: UpdatesThing, Name: "Lanvoy's updates"},
	"mail":                 {Kind: EmailThing, Name: "Lanvoy's email"},
	"documentation export": {Kind: ExportThing, Name: "Lanvoy's documentation export"},
	"lanvoy machine":       {Kind: LanvoyThing, Name: "the Lanvoy machine"},
}

// firstNumber returns the number after a subject's kind, or zero.
func firstNumber(subject string) int64 {
	_, rest, _ := strings.Cut(subject, ":")
	number, _, _ := strings.Cut(rest, ":")
	id, _ := strconv.ParseInt(number, 10, 64)
	return id
}

// things fills in what each flag is on: a backup server's attachment counts
// as its server, a backup job as its cluster, and a thing gone from the
// model leaves the flag on nothing.
func (s *Service) things(ctx context.Context, list []Flag) error {
	ids := map[string][]int64{}
	for i := range list {
		if t, ok := lanvoys[list[i].Subject]; ok {
			list[i].Thing = t
			continue
		}
		if kind, ok := on[list[i].Kind()]; ok {
			if id := firstNumber(list[i].Subject); id != 0 {
				ids[kind] = append(ids[kind], id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	// The attachments and jobs first, since they count as machines and
	// clusters.
	servers, err := s.lookup(ctx, "SELECT id, server_id FROM live.backup_attachments WHERE id = ANY($1)", ids["attachment"])
	if err != nil {
		return err
	}
	jobClusters, err := s.lookup(ctx, "SELECT id, cluster_id FROM live.backup_jobs WHERE id = ANY($1)", ids["job"])
	if err != nil {
		return err
	}
	for _, id := range servers {
		ids["machine"] = append(ids["machine"], id)
	}
	for _, id := range jobClusters {
		ids["cluster"] = append(ids["cluster"], id)
	}
	names := map[ThingKind]map[int64]string{}
	for kind, query := range map[ThingKind]string{
		MachineThing:    "SELECT id, host_name FROM live.machines WHERE id = ANY($1)",
		ClusterThing:    "SELECT id, name FROM live.clusters WHERE id = ANY($1)",
		KubernetesThing: "SELECT id, name FROM live.kubernetes_clusters WHERE id = ANY($1)",
		AssetThing:      "SELECT id, name FROM facts.assets WHERE id = ANY($1)",
		SubnetThing:     "SELECT id, network::text FROM facts.subnets WHERE id = ANY($1)",
	} {
		if names[kind], err = s.names(ctx, query, ids[string(kind)]); err != nil {
			return err
		}
	}
	for i := range list {
		kind, ok := on[list[i].Kind()]
		if !ok {
			continue
		}
		id := firstNumber(list[i].Subject)
		switch kind {
		case "attachment":
			kind, id = "machine", servers[id]
		case "job":
			kind, id = "cluster", jobClusters[id]
		}
		if name, ok := names[ThingKind(kind)][id]; ok {
			list[i].Thing = Thing{Kind: ThingKind(kind), ID: id, Name: name}
		}
	}
	return nil
}

// lookup maps ids to the ids a query pairs them with.
func (s *Service) lookup(ctx context.Context, query string, ids []int64) (map[int64]int64, error) {
	out := map[int64]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, query, ids)
	if err != nil {
		return nil, err
	}
	var id, to int64
	_, err = pgx.ForEachRow(rows, []any{&id, &to}, func() error {
		out[id] = to
		return nil
	})
	return out, err
}

// names maps ids to the names a query gives them.
func (s *Service) names(ctx context.Context, query string, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, query, ids)
	if err != nil {
		return nil, err
	}
	var id int64
	var name string
	_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		out[id] = name
		return nil
	})
	return out, err
}
