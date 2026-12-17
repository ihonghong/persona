//persona:layer application
package main

import (
	"context"
	"log"

	deepseekspeech "github.com/nwverse/persona/server/extensions/deepseek-speech"
)

func main() {
	if err := deepseekspeech.Run(context.Background(), ""); err != nil {
		log.Fatal(err)
	}
}
