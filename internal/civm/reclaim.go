package civm

func EmergencyAdmits(liveFreeGB, hardFloorGB, scratchBudgetGB int64) bool {
	if scratchBudgetGB <= 0 {
		return false
	}
	return liveFreeGB-hardFloorGB >= scratchBudgetGB
}
