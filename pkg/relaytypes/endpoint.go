package relaytypes

type Endpoint struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Continent string `json:"continent,omitempty"`
	Location  string `json:"location"`
	Endpoint  string `json:"endpoint"`
	PSK       string `json:"psk,omitempty"`
	Tier      string `json:"tier,omitempty"`
}
