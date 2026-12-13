package sandbox

// Feature names a Spec or ProcessSpec capability a backend honours. A spec
// that uses a feature the backend lacks is rejected, naming the field
// (pattern from gha-scaleset GHA-022). Isolation guarantees are Properties,
// not Features.
type Feature string

// FeatureSet is a set of features.
type FeatureSet = Set[Feature]

const (
	FeatureRootFSDir      Feature = "rootfs.dir"      // Spec.RootFS.Dir (image rootfs)
	FeatureReadOnlyRoot   Feature = "rootfs.readonly" // Spec.RootFS.ReadOnly
	FeatureImage          Feature = "image"           // Spec.Image (container image)
	FeatureImageAuth      Feature = "image.auth"      // Spec.ImageAuth (pull with credentials)
	FeatureInit           Feature = "init"            // Spec.Init / Spec.Env
	FeatureImageInit      Feature = "init.image"      // Spec.ImageInit (the image's own entrypoint)
	FeatureMounts         Feature = "mounts"          // Spec.Mounts (read-write)
	FeatureReadOnlyMounts Feature = "mounts.readonly" // Spec.Mounts with ReadOnly
	FeatureMountsReceive  Feature = "mounts.receive"  // Spec.Mounts with Receive
	FeatureNetworkHost    Feature = "network.host"    // Spec.Network = host
	FeatureNetworkNone    Feature = "network.none"    // Spec.Network = none (isolated)
	FeatureNetworkNamed   Feature = "network.named"   // Spec.Network = an engine network name
	FeatureNetworkShare   Feature = "network.share"   // Spec.ShareNetwork (another sandbox's network)
	FeatureDNS            Feature = "dns"             // Spec.DNS
	FeatureHosts          Feature = "hosts"           // Spec.Hosts
	FeatureLimitCPU       Feature = "limits.cpu"
	FeatureLimitMemory    Feature = "limits.memory"
	FeatureLimitPids      Feature = "limits.pids"
	FeatureLimitFloors    Feature = "limits.floors" // Limits.CPUShares / MemoryLowBytes / IOWeight
	FeatureLimitIO        Feature = "limits.io"     // Limits.IO (block IO throttles)
	FeatureLimitParent    Feature = "limits.parent" // Limits.Parent (cgroup parent)
	FeatureTmpfs          Feature = "fs.tmpfs"      // FS.TmpBytes / TmpNoexec
	FeatureShm            Feature = "fs.shm"        // FS.ShmBytes
	FeatureReadOnlyPaths  Feature = "fs.readonly"   // FS.ReadOnlyPaths
	FeatureIDMap          Feature = "idmap"         // Spec.UIDMap / GIDMap
	FeatureLabels         Feature = "labels"
	FeatureStdin          Feature = "exec.stdin"
	FeatureStderr         Feature = "exec.stderr" // stderr separate from stdout
	FeatureExecFiles      Feature = "exec.files"
	FeatureKeep           Feature = "keep" // Spec.Keep (state kept across sandboxes)
)

// SpecFeatures returns the features a spec uses.
func SpecFeatures(s Spec) FeatureSet {
	var used []Feature
	add := func(cond bool, f Feature) {
		if cond {
			used = append(used, f)
		}
	}
	add(s.RootFS.Dir != "", FeatureRootFSDir)
	add(s.RootFS.ReadOnly, FeatureReadOnlyRoot)
	add(s.Image != "", FeatureImage)
	add(s.ImageAuth.Set(), FeatureImageAuth)
	add(len(s.Init) > 0 || len(s.Env) > 0, FeatureInit)
	for _, m := range s.Mounts {
		add(!m.ReadOnly, FeatureMounts)
		add(m.ReadOnly, FeatureReadOnlyMounts)
		add(m.Receive, FeatureMountsReceive)
	}
	add(s.EffectiveNetwork() == NetworkHost, FeatureNetworkHost)
	add(s.ShareNetwork == "" && s.EffectiveNetwork() == NetworkNone, FeatureNetworkNone)
	add(s.Network.Named(), FeatureNetworkNamed)
	add(s.ShareNetwork != "", FeatureNetworkShare)
	add(len(s.DNS) > 0, FeatureDNS)
	add(len(s.Hosts) > 0, FeatureHosts)
	add(s.ImageInit, FeatureImageInit)
	add(s.Limits.CPUMillis > 0, FeatureLimitCPU)
	add(s.Limits.MemoryBytes > 0, FeatureLimitMemory)
	add(s.Limits.Pids > 0, FeatureLimitPids)
	add(s.Limits.HasFloors(), FeatureLimitFloors)
	add(s.Limits.IO.Set(), FeatureLimitIO)
	add(s.Limits.Parent != "", FeatureLimitParent)
	add(s.FS.TmpBytes > 0, FeatureTmpfs)
	add(s.FS.ShmBytes > 0, FeatureShm)
	add(len(s.FS.ReadOnlyPaths) > 0, FeatureReadOnlyPaths)
	add(len(s.UIDMap) > 0 || len(s.GIDMap) > 0, FeatureIDMap)
	add(len(s.Labels) > 0, FeatureLabels)
	add(s.Keep.Key != "", FeatureKeep)
	return NewSet(used...)
}

// ProcessFeatures returns the features a process spec uses.
func ProcessFeatures(p ProcessSpec) FeatureSet {
	var used []Feature
	if p.Stdin != nil {
		used = append(used, FeatureStdin)
	}
	if p.Stderr != nil {
		used = append(used, FeatureStderr)
	}
	if len(p.Files) > 0 {
		used = append(used, FeatureExecFiles)
	}
	return NewSet(used...)
}

// CheckFeatures returns an *UnsupportedError naming every feature in used
// that have lacks, or nil.
func CheckFeatures(backend string, have, used FeatureSet) error {
	miss := have.Missing(used)
	if miss.Len() == 0 {
		return nil
	}
	fields := make([]string, 0, miss.Len())
	for _, f := range miss.Items() {
		fields = append(fields, string(f))
	}
	return &UnsupportedError{Backend: backend, Fields: fields}
}

// CheckSpec validates s and checks it against b's features.
func CheckSpec(b Backend, s Spec) error {
	if err := s.Validate(); err != nil {
		return err
	}
	return CheckFeatures(b.Name(), b.Features(), SpecFeatures(s))
}
