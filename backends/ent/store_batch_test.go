// --------------------------------------------------------------
// SPDX-FileCopyrightText: Copyright © 2024 The Protobom Authors
// SPDX-FileType: SOURCE
// SPDX-License-Identifier: Apache-2.0
// --------------------------------------------------------------

package ent_test

import (
	"fmt"
	"testing"

	"github.com/protobom/protobom/pkg/sbom"
	"github.com/stretchr/testify/require"

	"github.com/protobom/storage/backends/ent"
	"github.com/protobom/storage/internal/backends/ent/node"
)

func batchDocument(count int) *sbom.Document {
	document := &sbom.Document{
		Metadata: &sbom.Metadata{
			Id: "batch-document", Name: "Synthetic inventory",
			SourceData: &sbom.SourceData{Format: "application/json"},
		},
		NodeList: &sbom.NodeList{},
	}
	for index := range count {
		document.NodeList.Nodes = append(document.NodeList.Nodes, &sbom.Node{
			Id: fmt.Sprintf("component-%d", index), Name: fmt.Sprintf("Component %d", index),
		})
	}

	if count > 1 {
		first := document.GetNodeList().GetNodes()[0]
		last := document.GetNodeList().GetNodes()[count-1]
		document.NodeList.RootElements = []string{first.GetId()}
		document.NodeList.Edges = []*sbom.Edge{{From: first.GetId(), To: []string{last.GetId()}, Type: sbom.Edge_dependsOn}}
		last.Hashes = map[int32]string{int32(sbom.HashAlgorithm_SHA256): "test-digest"}
		last.Properties = []*sbom.Property{{Name: "inventory", Data: "synthetic"}}
	}

	return document
}

func TestStoreNodeBatches(t *testing.T) {
	t.Parallel()

	const variableLimit = 999

	batchSize := variableLimit / len(node.Columns)
	for _, count := range []int{0, 1, batchSize, batchSize + 1} {
		t.Run(fmt.Sprintf("nodes_%d", count), func(t *testing.T) {
			t.Parallel()

			backend := ent.NewBackendWithSQLVariableLimit(t, variableLimit)
			document := batchDocument(count)
			require.NoError(t, backend.Store(document, nil))

			stored, err := backend.Ent().Document.Query().Only(backend.Context())
			require.NoError(t, err)
			nodes, err := stored.QueryNodes().All(backend.Context())
			require.NoError(t, err)
			require.Len(t, nodes, count)

			nodeList, err := stored.QueryNodeList().Only(backend.Context())
			require.NoError(t, err)
			listNodes, err := nodeList.QueryNodes().All(backend.Context())
			require.NoError(t, err)
			require.Len(t, listNodes, count)

			if count > 1 {
				last := document.GetNodeList().GetNodes()[count-1]
				storedLast, err := backend.Ent().Node.Query().Where(node.NativeIDEQ(last.GetId())).
					WithHashes().WithProperties().Only(backend.Context())
				require.NoError(t, err)
				require.Len(t, storedLast.Edges.Hashes, 1)
				require.Equal(t, "test-digest", storedLast.Edges.Hashes[0].HashData)
				require.Len(t, storedLast.Edges.Properties, 1)
				require.Equal(t, "synthetic", storedLast.Edges.Properties[0].Data)

				edges, err := nodeList.QueryEdgeTypes().All(backend.Context())
				require.NoError(t, err)
				require.Len(t, edges, 1)
				target, err := edges[0].QueryTo().Only(backend.Context())
				require.NoError(t, err)
				require.Equal(t, storedLast.ID, target.ID)
			}
		})
	}
}

func TestStoreNodeBatchRollback(t *testing.T) {
	t.Parallel()

	const variableLimit = 999

	backend := ent.NewBackendWithSQLVariableLimit(t, variableLimit)
	document := batchDocument(variableLimit/len(node.Columns) + 1)
	document.NodeList.Nodes[len(document.GetNodeList().GetNodes())-1].Id = ""
	require.ErrorContains(t, backend.Store(document, nil), "native_id")

	documents, err := backend.Ent().Document.Query().Count(backend.Context())
	require.NoError(t, err)
	require.Zero(t, documents)

	nodeLists, err := backend.Ent().NodeList.Query().Count(backend.Context())
	require.NoError(t, err)
	require.Zero(t, nodeLists)

	nodes, err := backend.Ent().Node.Query().Count(backend.Context())
	require.NoError(t, err)
	require.Zero(t, nodes)
}
