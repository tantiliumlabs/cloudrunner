package utils

import (
	"fmt"
	"math/rand"
	"time"
)

func GenerateID(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().Unix(), rand.Intn(10000))
}
