// jsonloop: encode and decode structured records with encoding/json in a loop.
package main

import (
	"encoding/json"
	"strconv"

	"gcbench/probe"
)

type Address struct {
	Street string
	City   string
	Zip    int
}

type Item struct {
	ID      int
	Name    string
	Tags    []string
	Price   float64
	Active  bool
	Address Address
}

func main() {
	probe.Run("jsonloop", func() int {
		items := make([]Item, 40)
		for i := range items {
			items[i] = Item{
				ID: i, Name: "item-" + strconv.Itoa(i), Tags: []string{"a", "bb", "ccc", strconv.Itoa(i)},
				Price: float64(i) * 1.25, Active: i%2 == 0,
				Address: Address{Street: "1 Main St", City: "Dhaka", Zip: 1000 + i},
			}
		}
		total := 0
		for i := 0; i < 6000; i++ {
			data, err := json.Marshal(items)
			if err != nil {
				panic(err)
			}
			var back []Item
			if err := json.Unmarshal(data, &back); err != nil {
				panic(err)
			}
			total += len(data) + len(back) + back[i%len(back)].Address.Zip
		}
		return total
	})
}
