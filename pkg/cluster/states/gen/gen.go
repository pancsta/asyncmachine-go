package main

import (
	ss "github.com/pancsta/asyncmachine-go/pkg/cluster/states"
	"github.com/pancsta/asyncmachine-go/tools/generator"
)

func main() {
	err := generator.WriteSchemaV3("",
		generator.GenSchemaV3([]generator.SchemaV3{
			{
				ExportName: "Cluster",
				States:     ss.ClusterStates,
				Schema:     ss.ClusterSchema,
				Groups:     ss.ClusterGroups,
			},
		}),
	)
	if err != nil {
		panic(err)
	}
}
