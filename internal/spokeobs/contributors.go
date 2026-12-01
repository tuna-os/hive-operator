package spokeobs

import (
	appsv1 "k8s.io/api/apps/v1"

	"github.com/tuna-os/hive-operator/internal/rotation"
)

// DefaultContributorNamespace holds the fleet-wide contributor Deployments
// when a HiveSpoke does not name another.
const DefaultContributorNamespace = "hive-contributors"

// ContribDeploys reads contributor Deployments the way reconcile_contributors
// does: the replica count and the first container's AGENT_BACKEND and
// AGENT_MODEL.
func ContribDeploys(items []appsv1.Deployment) []rotation.ContribDeploy {
	var out []rotation.ContribDeploy
	for _, d := range items {
		cd := rotation.ContribDeploy{Name: d.Name}
		if d.Spec.Replicas != nil {
			cd.Replicas = *d.Spec.Replicas
		}
		if cs := d.Spec.Template.Spec.Containers; len(cs) > 0 {
			for _, e := range cs[0].Env {
				switch e.Name {
				case "AGENT_BACKEND":
					cd.Backend = e.Value
				case "AGENT_MODEL":
					cd.Model = e.Value
				}
			}
		}
		out = append(out, cd)
	}
	return out
}
