package versions

import (
	v0 "github.com/thrasher-corp/gocryptotrader/config/versions/v0"
	v1 "github.com/thrasher-corp/gocryptotrader/config/versions/v1"
	v10 "github.com/thrasher-corp/gocryptotrader/config/versions/v10"
	v11 "github.com/thrasher-corp/gocryptotrader/config/versions/v11"
	v12 "github.com/thrasher-corp/gocryptotrader/config/versions/v12"
	v13 "github.com/thrasher-corp/gocryptotrader/config/versions/v13"
	v14 "github.com/thrasher-corp/gocryptotrader/config/versions/v14"
	v15 "github.com/thrasher-corp/gocryptotrader/config/versions/v15"
	v16 "github.com/thrasher-corp/gocryptotrader/config/versions/v16"
	v17 "github.com/thrasher-corp/gocryptotrader/config/versions/v17"
	v18 "github.com/thrasher-corp/gocryptotrader/config/versions/v18"
	v19 "github.com/thrasher-corp/gocryptotrader/config/versions/v19"
	v2 "github.com/thrasher-corp/gocryptotrader/config/versions/v2"
	v20 "github.com/thrasher-corp/gocryptotrader/config/versions/v20"
	v21 "github.com/thrasher-corp/gocryptotrader/config/versions/v21"
	v22 "github.com/thrasher-corp/gocryptotrader/config/versions/v22"
	v23 "github.com/thrasher-corp/gocryptotrader/config/versions/v23"
	v24 "github.com/thrasher-corp/gocryptotrader/config/versions/v24"
	v25 "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	v26 "github.com/thrasher-corp/gocryptotrader/config/versions/v26"
	v3 "github.com/thrasher-corp/gocryptotrader/config/versions/v3"
	v4 "github.com/thrasher-corp/gocryptotrader/config/versions/v4"
	v5 "github.com/thrasher-corp/gocryptotrader/config/versions/v5"
	v6 "github.com/thrasher-corp/gocryptotrader/config/versions/v6"
	v7 "github.com/thrasher-corp/gocryptotrader/config/versions/v7"
	v8 "github.com/thrasher-corp/gocryptotrader/config/versions/v8"
	v9 "github.com/thrasher-corp/gocryptotrader/config/versions/v9"
)

func newManager() *manager {
	m := &manager{}
	m.registerVersion(0, &v0.Version{})
	m.registerVersion(1, &v1.Version{})
	m.registerVersion(2, &v2.Version{})
	m.registerVersion(3, &v3.Version{})
	m.registerVersion(4, &v4.Version{})
	m.registerVersion(5, &v5.Version{})
	m.registerVersion(6, &v6.Version{})
	m.registerVersion(7, &v7.Version{})
	m.registerVersion(8, &v8.Version{})
	m.registerVersion(9, &v9.Version{})
	m.registerVersion(10, &v10.Version{})
	m.registerVersion(11, &v11.Version{})
	m.registerVersion(12, &v12.Version{})
	m.registerVersion(13, &v13.Version{})
	m.registerVersion(14, &v14.Version{})
	m.registerVersion(15, &v15.Version{})
	m.registerVersion(16, &v16.Version{})
	m.registerVersion(17, &v17.Version{})
	m.registerVersion(18, &v18.Version{})
	m.registerVersion(19, &v19.Version{})
	m.registerVersion(20, &v20.Version{})
	m.registerVersion(21, &v21.Version{})
	m.registerVersion(22, &v22.Version{})
	m.registerVersion(23, &v23.Version{})
	m.registerVersion(24, &v24.Version{})
	m.registerVersion(25, &v25.Version{})
	m.registerVersion(26, &v26.Version{})
	return m
}
