package main

import "testing"

func TestGatewayOperationInventory(t *testing.T) {
	spec, err := readYAML("../../openapi/gateway.yaml")
	if err != nil {
		t.Fatal(err)
	}
	classes, err := loadClasses()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkCoverage(spec, classes); err != nil {
		t.Fatal(err)
	}
}
