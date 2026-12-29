package runtime

import "errors"

var (
	errNoAdapterController       = errors.New("adapter controller is not available")
	errWorkingSetUnavailable     = errors.New("working set provider is not available")
	errEmotionUnavailable        = errors.New("emotion provider is not available")
	errCognitiveStoreUnavailable = errors.New("cognitive store is not available")
	errConversationIDRequired    = errors.New("conversation id is required")
)
