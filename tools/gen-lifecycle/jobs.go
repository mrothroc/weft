package main

import "fmt"

type resolvedOutputs struct {
	goOutPath    string
	embedOutPath string
	openAPIOut   string
	packageName  string
}

type resolvedEntity struct {
	entityName  string
	entityTitle string
}

type resolvedSymbols struct {
	statesFunc   string
	validFunc    string
	typeName     string
	schemaName   string
	processConst string
}

func resolveOutputs(cfg config, idx, count int, inputPath string) (resolvedOutputs, error) {
	goOutPath, err := pickOutput(cfg.goOuts, idx, count)
	if err != nil {
		return resolvedOutputs{}, fmt.Errorf("gen-lifecycle: --go-out: %w", err)
	}
	embedOutPath, err := pickOutput(cfg.embedOuts, idx, count)
	if err != nil {
		return resolvedOutputs{}, fmt.Errorf("gen-lifecycle: --embed-out: %w", err)
	}
	openAPIOut, err := pickOutput(cfg.openAPIOuts, idx, count)
	if err != nil {
		return resolvedOutputs{}, fmt.Errorf("gen-lifecycle: --openapi-out: %w", err)
	}
	if goOutPath == "" && embedOutPath == "" && openAPIOut == "" {
		return resolvedOutputs{}, fmt.Errorf("gen-lifecycle: input %q has no output path configured", inputPath)
	}

	packageName := ""
	if goOutPath != "" || embedOutPath != "" {
		packageName, err = pickRequired(cfg.packages, idx, "package")
		if err != nil {
			return resolvedOutputs{}, err
		}
		if err := validateIdentifier(packageName); err != nil {
			return resolvedOutputs{}, fmt.Errorf("gen-lifecycle: invalid --package %q: %w", packageName, err)
		}
	}

	return resolvedOutputs{
		goOutPath:    goOutPath,
		embedOutPath: embedOutPath,
		openAPIOut:   openAPIOut,
		packageName:  packageName,
	}, nil
}

func resolveEntity(parsed *parsedDefinition, cfg config, idx int) (resolvedEntity, error) {
	entityName, entityTitle := deriveEntity(parsed.definition.Name)
	if entityNameOverride, err := pickOptional(cfg.entityNames, idx); err != nil {
		return resolvedEntity{}, fmt.Errorf("gen-lifecycle: --entity-name: %w", err)
	} else if entityNameOverride != "" {
		entityName = entityNameOverride
	}
	if entityTitleOverride, err := pickOptional(cfg.entityTitles, idx); err != nil {
		return resolvedEntity{}, fmt.Errorf("gen-lifecycle: --entity-title: %w", err)
	} else if entityTitleOverride != "" {
		entityTitle = entityTitleOverride
	}
	if err := validateIdentifier(entityTitle); err != nil {
		return resolvedEntity{}, fmt.Errorf("gen-lifecycle: invalid --entity-title %q: %w", entityTitle, err)
	}

	return resolvedEntity{
		entityName:  entityName,
		entityTitle: entityTitle,
	}, nil
}

func resolveSymbols(cfg config, idx int, entityTitle string) (resolvedSymbols, error) {
	statesFunc, err := pickOptional(cfg.statesFuncs, idx)
	if err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: --states-func: %w", err)
	}
	if statesFunc == "" {
		statesFunc = entityTitle + "Statuses"
	}
	if err := validateIdentifier(statesFunc); err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: invalid --states-func %q: %w", statesFunc, err)
	}

	validFunc, err := pickOptional(cfg.validFuncs, idx)
	if err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: --valid-func: %w", err)
	}
	if validFunc == "" {
		validFunc = "Is" + entityTitle + "Status"
	}
	if err := validateIdentifier(validFunc); err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: invalid --valid-func %q: %w", validFunc, err)
	}

	typeName, err := pickOptional(cfg.typeNames, idx)
	if err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: --type-name: %w", err)
	}
	if typeName == "" {
		typeName = entityTitle + "Status"
	}
	if err := validateIdentifier(typeName); err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: invalid --type-name %q: %w", typeName, err)
	}

	schemaName, err := pickOptional(cfg.schemaNames, idx)
	if err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: --schema-name: %w", err)
	}
	if schemaName == "" {
		schemaName = entityTitle + "Status"
	}
	if err := validateIdentifier(schemaName); err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: invalid --schema-name %q: %w", schemaName, err)
	}

	processConst, err := pickOptional(cfg.processConsts, idx)
	if err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: --process-const: %w", err)
	}
	if processConst == "" {
		processConst = entityTitle + "ProcessName"
	}
	if err := validateIdentifier(processConst); err != nil {
		return resolvedSymbols{}, fmt.Errorf("gen-lifecycle: invalid --process-const %q: %w", processConst, err)
	}

	return resolvedSymbols{
		statesFunc:   statesFunc,
		validFunc:    validFunc,
		typeName:     typeName,
		schemaName:   schemaName,
		processConst: processConst,
	}, nil
}

func buildJob(inputPath string, parsed *parsedDefinition, entity resolvedEntity, outputs resolvedOutputs, symbols resolvedSymbols) job {
	return job{
		inputPath:    inputPath,
		sourceLabel:  stableSourceLabel(inputPath),
		goOutPath:    outputs.goOutPath,
		embedOutPath: outputs.embedOutPath,
		openAPIOut:   outputs.openAPIOut,
		packageName:  outputs.packageName,
		statesFunc:   symbols.statesFunc,
		validFunc:    symbols.validFunc,
		processConst: symbols.processConst,
		processName:  parsed.definition.Name,
		entityName:   entity.entityName,
		entityTitle:  entity.entityTitle,
		typeName:     symbols.typeName,
		schemaName:   symbols.schemaName,
		yamlContent:  string(parsed.yamlData),
		states:       parsed.states,
	}
}
