# <img src="https://pancsta.github.io/assets/asyncmachine-go/logo-25.png" /> /pkg/cluster

[`cd /`](/README.md)

> [!NOTE]
> **asyncmachine-go** is a declarative execution model based on AOP, actor model, and state machines.

**/pkg/cluster** is a Raft-like cluster of aRPC servers with a single leader, elections, and automatic failover for
cluster clients. Each clustered server has to have the same schema, which must implement
[`/pkg/cluster/states.ClusterSchema`](/pkg/cluster/states/ss_cluster.go). All the endpoints have to be provided for both clients and cluster machines.

## Schema

```go
// output

type ClusterStatesDef struct {
	*am.StatesBase
	ClusterVoting            string
	ClusterLeader            string
	ClusterCommiting         string
	ClusterCommited          string
	ClusterSyncing           string
	ClusterSynced            string
	ClusterErrNetwork        string
	ClusterErrHandlerTimeout string
	ClusterStart             string
	ClusterReady             string
	ClusterHealthcheck       string
	ClusterHeartbeat         string
	ClusterErrConnecting     string
	ClusterConnecting        string
	ClusterConnected         string
	ClusterConnectedFully    string
	ClusterDisconnecting     string
	ClusterDisconnected      string
}

// source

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
```

## Usage

```go
import "github.com/pancsta/asyncmachine-go/pkg/cluster"

// ...

// start a cluster machine on a known address, with all peer endpoints
m1, err := cluster.NewClusterMachine(ctx, "m1", schema, names,
    "127.0.0.1:7001", []string{"127.0.0.1:7002", "127.0.0.1:7003"}, nil)
if err != nil {
    panic(err)
}
defer m1.Stop()

// ...

// connect to the cluster
client, err := cluster.NewClient("client", schema, names,
    []string{"127.0.0.1:7001", "127.0.0.1:7002", "127.0.0.1:7003"}, nil)
if err != nil {
    panic(err)
}
defer client.Stop()

// mutate and wait for the leader
client.Add1(ss.Foo, nil)
<-client.When1(ss.Foo, ctx)
```

## Diagram

<div align="center">
    <a href="https://pancsta.github.io/assets/asyncmachine-go/diagrams/raft-cluster.d2.dark.svg">
        <img
            src="https://pancsta.github.io/assets/asyncmachine-go/diagrams/raft-cluster.d2.dark.svg"
            alt="Raft cluster diagram" />
    </a>
</div>

## Transition Handlers

Because aRPC servers can't have transition handlers bound, the states of
interest should be piped to a separate instance of
[`/pkg/machine.Machine`](/pkg/machine/README.md) (aka "handler machine"), which
will execute code based on the clock values of the aRPC client.

## TODO

- more states, less locks
- adding new cluster machines to an existing cluster
- peer list exchange
- handler support for cluster machines?

## Documentation

- [API /pkg/cluster](https://code.asyncmachine.dev/pkg/github.com/pancsta/asyncmachine-go/pkg/cluster.html)
- [godoc /pkg/cluster](https://pkg.go.dev/github.com/pancsta/asyncmachine-go/pkg/cluster)

## Status

Initial implementation, not semantically versioned.

## monorepo

- [`/pkg/rpc`](/pkg/rpc/README.md)

[Go back to the monorepo root](/README.md) to continue reading.
