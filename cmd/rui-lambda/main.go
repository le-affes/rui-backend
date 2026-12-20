package main

import (
	"github.com/aws/aws-lambda-go/lambda"
	"log"
	"rui/internal/lambdahttp"
	"rui/internal/runtime"
)

func main() {
	h, err := runtime.Production()
	if err != nil {
		log.Fatal(err)
	}
	lambda.Start(lambdahttp.New(h).Invoke)
}
