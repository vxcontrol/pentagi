package rdb

import (
	"slices"

	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
)

func init() {
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterStructValidation(validateTableFilter, TableFilter{})
	}
}

func scalar(v any) bool {
	switch v.(type) {
	case string, float64, bool:
		return true
	}
	return false
}

func validateTableFilter(sl validator.StructLevel) {
	f := sl.Current().Interface().(TableFilter)

	list, isList := f.Value.([]any)
	switch {
	case isList && len(list) == 0:
		sl.ReportError(f.Value, "Value", "value", "nonempty", "")
	case isList && slices.Contains([]string{"<", "<=", ">=", ">"}, f.Operator):
		sl.ReportError(f.Value, "Value", "value", "scalar", f.Operator)
	case isList:
		if slices.ContainsFunc(list, func(v any) bool { return !scalar(v) }) {
			sl.ReportError(f.Value, "Value", "value", "scalars", "")
		}
	case f.Operator == "in":
		sl.ReportError(f.Value, "Value", "value", "list", f.Operator)
	case !scalar(f.Value):
		sl.ReportError(f.Value, "Value", "value", "scalar", "")
	}
}
