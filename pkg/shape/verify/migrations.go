// Copyright (c) 2027 qiangli
// See LICENSE for licensing information

package verify

import "github.com/qiangli/yoke/pkg/shape/state"

// Database change recognition lives beside the pointer it guards
// (state.Store.SetActive); these names keep the verifier's callers.
type MigrationDiff = state.MigrationDiff

const MigrationDetectionLimitation = state.MigrationDetectionLimitation

var (
	DiffMigrations           = state.DiffMigrations
	DiffMigrationTrees       = state.DiffMigrationTrees
	IsMigrationFile          = state.IsMigrationFile
	IsImmutableMigrationFile = state.IsImmutableMigrationFile
)
