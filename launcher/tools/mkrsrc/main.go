package main

import (
	"log"
	"os"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

// 아이콘(ID 32512: 창 아이콘으로도 쓰임)과 파일 정보를 .syso 로 만든다.
func main() {
	f, err := os.Open(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	icon, err := winres.LoadICO(f)
	if err != nil {
		log.Fatal(err)
	}
	rs := winres.ResourceSet{}
	if err := rs.SetIcon(winres.ID(32512), icon); err != nil {
		log.Fatal(err)
	}
	vi := version.Info{}
	vi.SetFileVersion(os.Args[3])
	vi.SetProductVersion(os.Args[3])
	for k, v := range map[string]string{
		version.FileDescription:  "DW Tech 원격지원",
		version.ProductName:      "DW Tech 원격지원",
		version.CompanyName:      "DW Tech",
		version.LegalCopyright:   "© 2026 DW Tech",
		version.OriginalFilename: "DWTech-Remote.exe",
	} {
		vi.Set(version.LangDefault, k, v)
	}
	rs.SetVersionInfo(vi)
	out, err := os.Create(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()
	if err := rs.WriteObject(out, winres.ArchAMD64); err != nil {
		log.Fatal(err)
	}
}
