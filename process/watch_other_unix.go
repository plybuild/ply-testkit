//go:build unix && !darwin

package process

func startGroupWatch(int) (*groupWatch, error) {
	return nil, nil
}

func (*groupWatch) onlyMember(int) (bool, error) {
	return false, nil
}
