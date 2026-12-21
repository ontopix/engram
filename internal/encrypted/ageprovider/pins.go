package ageprovider

import "runtime"

// Official age v1.4.0 executables. See EXPERIMENT.md for archive digests,
// Sigsum verification and the exact binary extraction procedure.
type binary struct {
	name   string
	size   int64
	digest string
}

var age, keygen = releaseBinaries(runtime.GOOS, runtime.GOARCH)

func releaseBinaries(goos, arch string) (binary, binary) {
	switch goos + "/" + arch {
	case "darwin/arm64":
		return binary{"age", 6521202, "07af3c9eb6db71ff3a59ab89a08fa7af08bd80bbf4d8295b1c5fe0a61de2dc81"},
			binary{"age-keygen", 3806626, "950cb06b5860ead929d6723d71e9aa126ff6a70f49ed3c7084a1e416dd78f152"}
	case "linux/amd64":
		return binary{"age", 7020545, "6626cb0c408c915ed7a0142e07a372407b7026acc851ae9850bdfed17f5707af"},
			binary{"age-keygen", 4051324, "bcc001aa922dd062ebc8a83385abac101737e3cab7e7efc316097c374fabb7e3"}
	case "linux/arm64":
		return binary{"age", 6550664, "e4421cf4609c8a83ed592883e4db33e52749652dd112278acadd86af89cbebec"},
			binary{"age-keygen", 3853943, "d39bd4691bbde42d45650bde691c672ee01fae0462fe719a6ed223441622a523"}
	default:
		return binary{name: "age"}, binary{name: "age-keygen"}
	}
}
