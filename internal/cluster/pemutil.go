package cluster

import (
	"encoding/pem"
	"sync"
)

type pemBlock = pem.Block

func decodePEM(b []byte) (*pem.Block, []byte) { return pem.Decode(b) }

var joinMu sync.Mutex
