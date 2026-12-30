package main

import (
	"reflect"

	"github.com/go-playground/validator/v10"
)

// validatorAdapter adapts our custom validator to Gin's validator interface
type validatorAdapter struct {
	validator *validator.Validate
}

func (v *validatorAdapter) ValidateStruct(obj interface{}) error {
	t := reflect.TypeOf(obj)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil // maps and lists have no validation tags
	}
	return v.validator.Struct(obj)
}

func (v *validatorAdapter) Engine() interface{} {
	return v.validator
}
