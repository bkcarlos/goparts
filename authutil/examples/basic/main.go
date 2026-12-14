package main

import (
	"fmt"
	"log"

	"github.com/bkcarlos/goparts/authutil"
)

func main() {
	hasher, err := authutil.NewPasswordHasher(authutil.Params{Memory: 1024, Time: 1, Threads: 1, SaltLen: 16, KeyLen: 32})
	if err != nil {
		log.Fatal(err)
	}
	stored, err := hasher.Hash("correct horse battery staple")
	if err != nil {
		log.Fatal(err)
	}
	ok, err := hasher.Verify("correct horse battery staple", stored)
	fmt.Println("password ok:", ok, err)
	fmt.Println("unknown user burns the same time:", hasher.DummyVerify("anything"))

	token, _ := authutil.NewPrefixedToken("vmcp_", 32)
	fmt.Println("store only:", len(authutil.SHA256Hex(token)), "hex chars of the digest")

	fmt.Println(authutil.SafeRedirect("//evil.com", "/"), authutil.SafeRedirect("/dashboard", "/"))
}
