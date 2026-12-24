package approval

// ApproveExec checks whether a thought may run a program. command is the
// policy key: the bare name for a program found on PATH, or its absolute path.
// resolved is where it actually lives, shown to the user.
func (a *Approver) ApproveExec(command, resolved string) (bool, error) {
	for _, policy := range []*Policy{a.thoughtPolicy, a.globalPolicy} {
		if entry := policy.Exec.MatchExec(command); entry != nil {
			if entry.Approval == ApprovalAllow {
				return true, nil
			}
			if entry.Approval == ApprovalDeny {
				return false, nil
			}
		}
	}
	for _, policy := range []*Policy{a.thoughtPolicy, a.globalPolicy} {
		if policy.Exec.Default == ApprovalAllow {
			return true, nil
		}
		if policy.Exec.Default == ApprovalDeny {
			return false, nil
		}
	}

	if !a.canPrompt() {
		return false, nil
	}

	detail := command
	if resolved != "" && resolved != command {
		detail = command + "  (" + resolved + ", with any arguments)"
	}
	decision, err := a.prompt("exec", detail)
	if err != nil {
		return false, err
	}
	switch decision {
	case promptAlways:
		a.thoughtPolicy.AddExecEntry(command, ApprovalAllow, SourcePrompt)
		a.saveThoughtPolicy()
	case promptDeny:
		a.thoughtPolicy.AddExecEntry(command, ApprovalDeny, SourcePrompt)
		a.saveThoughtPolicy()
	}
	return decision == promptAlways || decision == promptOnce, nil
}
