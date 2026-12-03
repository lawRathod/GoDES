package export

// ExportRun writes all non-zero fields of run to dir using a RunExporter.
func ExportRun(dir string, run Run) (err error) {
	e, err := New(dir)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := e.Close(); err == nil {
			err = cerr
		}
	}()

	if run.Config != nil {
		if err := e.WriteConfig(run.Config); err != nil {
			return err
		}
	}
	if metadataSet(run.Metadata) {
		if err := e.WriteMetadata(run.Metadata); err != nil {
			return err
		}
	}
	if len(run.MonitorSummaries) > 0 {
		if err := e.WriteMetrics(run.MonitorSummaries); err != nil {
			return err
		}
	}
	if len(run.ScenarioSnapshots) > 0 {
		if err := e.WriteScenarioSnapshots(run.ScenarioSnapshots); err != nil {
			return err
		}
	}
	if run.Results != nil {
		if err := e.WriteResults(run.Results); err != nil {
			return err
		}
	}
	if run.Log != "" {
		if err := e.WriteLog(run.Log); err != nil {
			return err
		}
	}
	return nil
}
