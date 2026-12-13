package main

// Stop metadata is independent of both the legacy helper result and the cleanup
// status mask. It records an attempt to terminate this session's own Job, not
// whether that call succeeded, the core exited, or the network was cleaned up.
const tunExitForceAttempted = 0x100

type tunExitMetadataOutcome struct {
	cause          error
	forceAttempted bool
}

func (e tunExitMetadataOutcome) Error() string {
	if !e.forceAttempted {
		return e.cause.Error()
	}
	return e.cause.Error() + "；停止诊断：曾尝试强制结束本次专属 Job，此标记不等于强停完成"
}

func (e tunExitMetadataOutcome) Unwrap() error { return e.cause }

func applyTunExitMetadata(code int, forceAttempted bool) int {
	if forceAttempted {
		code |= tunExitForceAttempted
	}
	return code
}

func tunStageCleanupExit(code int) int {
	metadata := code & tunExitForceAttempted
	return (tunCleanupFromExit(uint32(code)) | tunCleanupStage).exitCode() | metadata
}
