package analysisform

// Form component type identifiers.
//
// These mirror the `type` field written by the frontend form builder
// (go-brave-ui, COMPONENT_IMPLEMENTATIONS / COMPONENT_META) and are used server
// side to branch on a form item's component kind. Keeping them as constants
// avoids typo-prone string literals being duplicated across packages.
const (
	// CollectedAssaySelect is the table picker over upstream results that projects
	// one form field per collected column.
	FileSelect = "FileSelect"

	// DatasetSelect picks one project dataset plus one wildcard pattern per
	// declared column (e.g. reads1 / reads2) and expands the matching dataset
	// files into one row per sample: `reads: [{reads1: {...}, reads2: {...}}]`.
	DatasetSelect = "DatasetSelect"
)
