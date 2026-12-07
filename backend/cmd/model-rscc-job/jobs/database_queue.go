package jobs

import (
	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/modelcomputation"
	"dynamic-pdb/backend/internal/models"
)

// NewDatabaseQueue is the model_computations table's model_rscc rows. A value is current when it
// came from software, the job's pinned cctbx.
func NewDatabaseQueue(database *db.DB, software models.ComputationSoftware) (*modelcomputation.DatabaseQueue, error) {
	return modelcomputation.NewDatabaseQueue(database.ModelComputations, models.ModelComputationKindRSCC, software,
		modelcomputation.DueRows{
			Add:   database.ModelComputations.AddModelRSCCDue,
			Count: database.ModelComputations.DueModelRSCCCount,
		})
}

// NewMolProbityQueue is the model_computations table's molprobity rows. A value is current when it
// came from software, the job's pinned cctbx.
func NewMolProbityQueue(database *db.DB, software models.ComputationSoftware) (*modelcomputation.DatabaseQueue, error) {
	return modelcomputation.NewDatabaseQueue(database.ModelComputations, models.ModelComputationKindMolProbity, software,
		modelcomputation.DueRows{
			Add:   database.ModelComputations.AddMolProbityDue,
			Count: database.ModelComputations.DueMolProbityCount,
		})
}
