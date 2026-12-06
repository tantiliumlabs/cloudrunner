package domain

// Backwards-compatibility aliases for older swagger/docs and handlers.
// These keep the build working while the API migrates to the unified posture model.

type RBACSummary = RBACRiskSummary

type Recommendation = RecommendedAction

type RiskPriority = RiskItem
