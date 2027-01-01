//go:build !tinygo && !noreflect

// Package states contains the state schema for cluster machines.
//
//go:generate go run ./gen
package states

import (
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ss "github.com/pancsta/asyncmachine-go/pkg/states"
	. "github.com/pancsta/asyncmachine-go/pkg/states/global"
)

// ClusterNestedStatesDef groups all cluster states, exposed under the "Cluster"
// prefix.
type ClusterNestedStatesDef struct {
	*am.StatesBase

	// Voting - a node is collecting votes in an election.
	Voting string
	// Leader - a node is the current leader.
	Leader string
	// Commiting - the leader is committing an entry.
	Commiting string
	// Commited - the entry has been committed by a quorum.
	Commited string
	// Syncing - a follower is syncing state from the leader.
	Syncing string
	// Synced - a follower is in sync with the leader.
	Synced string

	// inherit from BasicStatesDef (nested under Cluster in ClusterSchema)
	*ss.BasicStatesDef
	// inherit from ConnPoolStatesDef (nested under Cluster in ClusterSchema)
	*ss.ConnPoolStatesDef
}

// ClusterStatesDef contains all the states of the Cluster state machine.
type ClusterStatesDef struct {
	*am.StatesBaseNested

	// Cluster groups all Cluster states under the "Cluster" prefix.
	Cluster *ClusterNestedStatesDef
}

// ClusterGroupsDef contains all the state groups of the Cluster state schema.
type ClusterGroupsDef struct {
	ClusterRole   S
	ClusterSync   S
	ClusterCommit S
}

// ClusterSchema represents all relations and properties of ClusterStates.
var ClusterSchema = ssC.Cluster.Nest(
	ss.BasicSchema.Merge(ss.ConnPoolSchema),
	ss.BasicStates.Names().Add(
		ss.ConnPoolStates.Names().Remove1(am.StateException),
	),
).Merge(am.Schema{
	ssC.Cluster.Voting: {
		Remove: S{ssC.Cluster.Leader},
	},
	ssC.Cluster.Leader: {
		Remove: S{ssC.Cluster.Voting},
	},
	ssC.Cluster.Commiting: {
		Remove: S{ssC.Cluster.Commited},
	},
	ssC.Cluster.Commited: {
		Remove: S{ssC.Cluster.Commiting},
	},
	ssC.Cluster.Syncing: {
		Remove: S{ssC.Cluster.Synced},
	},
	ssC.Cluster.Synced: {
		Remove: S{ssC.Cluster.Syncing},
	},
})

// EXPORTS AND GROUPS

var (
	ssC = am.NewStates(ClusterStatesDef{})
	sgC = am.NewStateGroups(ClusterGroupsDef{
		ClusterRole:   S{ssC.Cluster.Voting, ssC.Cluster.Leader},
		ClusterSync:   S{ssC.Cluster.Syncing, ssC.Cluster.Synced},
		ClusterCommit: S{ssC.Cluster.Commiting, ssC.Cluster.Commited},
	})

	// ClusterStates contains all the states for the Cluster schema.
	ClusterStates = ssC
	// ClusterGroups contains all the state groups for the Cluster schema.
	ClusterGroups = sgC
)
