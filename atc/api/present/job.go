package present

import (
	"github.com/concourse/concourse/v8/atc"
	"github.com/concourse/concourse/v8/atc/api/accessor"
	"github.com/concourse/concourse/v8/atc/db"
)

func Job(
	teamName string,
	job db.Job,
	access accessor.Access,
	inputs []atc.JobInput,
	outputs []atc.JobOutput,
	finishedBuild db.Build,
	nextBuild db.Build,
	transitionBuild db.Build,
) atc.Job {
	var presentedNextBuild, presentedFinishedBuild, presentedTransitionBuild *atc.Build

	if nextBuild != nil {
		presented := Build(nextBuild, job, access)
		presentedNextBuild = &presented
	}

	if finishedBuild != nil {
		presented := Build(finishedBuild, job, access)
		presentedFinishedBuild = &presented
	}

	if transitionBuild != nil {
		presented := Build(transitionBuild, job, access)
		presentedTransitionBuild = &presented
	}
	sanitizedInputs := make([]atc.JobInput, 0, len(inputs))
	for _, input := range inputs {
		sanitizedInputs = append(sanitizedInputs, atc.JobInput{
			Name:     input.Name,
			Resource: input.Resource,
			Passed:   input.Passed,
			Trigger:  input.Trigger,
		})
	}

	sanitizedOutputs := make([]atc.JobOutput, 0, len(outputs))
	for _, output := range outputs {
		sanitizedOutputs = append(sanitizedOutputs, atc.JobOutput{
			Name:     output.Name,
			Resource: output.Resource,
		})
	}

	atcJob := atc.Job{
		ID: job.ID(),

		Name:                 job.Name(),
		PipelineID:           job.PipelineID(),
		PipelineName:         job.PipelineName(),
		PipelineInstanceVars: job.PipelineInstanceVars(),
		TeamName:             teamName,
		DisableManualTrigger: job.DisableManualTrigger(),
		DisableReruns:        job.DisableReruns(),
		Paused:               job.Paused(),
		PausedBy:             job.PausedBy(),
		PausedComment:        job.PausedComment(),
		FirstLoggedBuildID:   job.FirstLoggedBuildID(),
		FinishedBuild:        presentedFinishedBuild,
		NextBuild:            presentedNextBuild,
		TransitionBuild:      presentedTransitionBuild,
		HasNewInputs:         job.HasNewInputs(),

		Inputs:  sanitizedInputs,
		Outputs: sanitizedOutputs,

		Groups: job.Tags(),
	}

	if !job.PausedAt().IsZero() {
		atcJob.PausedAt = job.PausedAt().Unix()
	}

	return atcJob
}
