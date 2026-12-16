package streams

func mergeScalarPartitions(row *planNode) {
	if len(row.keys) < 2 || len(row.keys) != len(row.inputs) {
		return
	}
	for _, input := range row.inputs {
		if input.partitionWidth() != 1 {
			return
		}
	}
	positions := make(map[string]int, len(row.keys))
	n := 0
	for i, expression := range row.keys {
		id := sourceExpression(expression, row.alias)
		if existing, found := positions[id]; found {
			previous := &row.inputs[existing]
			if previous.intersection == nil {
				*previous = requestValue{intersection: []requestValue{*previous, row.inputs[i]}}
			} else {
				previous.intersection = append(previous.intersection, row.inputs[i])
			}
			continue
		}
		positions[id] = n
		row.keys[n], row.inputs[n] = expression, row.inputs[i]
		n++
	}
	row.keys, row.inputs = row.keys[:n], row.inputs[:n]
}

func (input requestValue) partitionWidth() int {
	if len(input.lookups) == 0 {
		return 1
	}
	index := input.lookups[0]
	if index.requestRows != nil {
		return len(index.requestRows.values)
	}
	return len(index.outputs)
}
