// Copyright © 2016-2022 Wei Shen <shenwei356@gmail.com>
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.

package cmd

import (
	"fmt"
	"io/fs"
	"strings"
	"sync"

	"github.com/shenwei356/breader"
	"github.com/shenwei356/xopen"
	"github.com/spf13/cobra"
	"github.com/suggest-go/suggest/pkg/dictionary"
	"github.com/suggest-go/suggest/pkg/metric"
	"github.com/suggest-go/suggest/pkg/suggest"
)

// name2taxidCmd converts taxon names to TaxIds
var name2taxidCmd = &cobra.Command{
	Use:   "name2taxid",
	Short: "Convert taxon names to TaxIds",
	Long: `Convert taxon names to TaxIds

The first fuzzy search (-f) creates an index in --data-dir for the selected
--sci-name and --fuzzy-ngram settings. Later searches with the same settings
load the index and names.dmp in parallel.

If nodes.dmp is newer than the index, fuzzy searches print a warning.
Use -I/--update-index to rebuild the index. With input from files or stdin,
the command then runs an exact search by default or a fuzzy search with -f.
With no input, -I only rebuilds the index.

Attention:

  1. Some TaxIds share the same names, e.g, Drosophila.
     These input lines are duplicated with multiple TaxIds.

    $ echo Drosophila | taxonkit name2taxid | taxonkit lineage -i 2 -r -L
    Drosophila      7215    genus
    Drosophila      32281   subgenus
    Drosophila      2081351 genus

`,
	Run: func(cmd *cobra.Command, args []string) {
		config := getConfigs(cmd)

		printRank := getFlagBool(cmd, "show-rank")
		field := getFlagPositiveInt(cmd, "name-field") - 1
		limitToSciName := getFlagBool(cmd, "sci-name")
		fuzzy := getFlagBool(cmd, "fuzzy")
		updateIndex := getFlagBool(cmd, "update-index")
		fuzzyTopN := getFlagPositiveInt(cmd, "fuzzy-top-n")
		fuzzyNgram := getFlagInt(cmd, "fuzzy-ngram")
		if fuzzyNgram < 2 || ((fuzzy || updateIndex) && fuzzyNgram > 8) {
			checkError(fmt.Errorf("the value of -N/--fuzzy-ngram (%d) should be between 2 and 8", fuzzyNgram))
		}
		_metricS := strings.ToLower(getFlagString(cmd, "fuzzy-metric"))
		fuzzySimi := getFlagFloat64(cmd, "fuzzy-simi")
		if fuzzySimi < 0 || fuzzySimi > 1 {
			checkError(fmt.Errorf("the value of -t/--fuzzy-simi (%f) should be in [0, 1]", fuzzySimi))
		}
		var _metric metric.Metric
		switch _metricS {
		case "cosine":
			_metric = metric.CosineMetric()
		case "dice":
			_metric = metric.DiceMetric()
		case "exact":
			_metric = metric.ExactMetric()
		case "jaccard":
			_metric = metric.JaccardMetric()
		case "overlap":
			_metric = metric.OverlapMetric()
		default:
			checkError(fmt.Errorf("invalid value for -m/--fuzzy-metric: %s", _metricS))
		}

		indexPath := nameIndexPath(config.DataDir, limitToSciName, fuzzyNgram)
		files := getFileList(args)
		if len(files) == 1 && isStdin(files[0]) && !xopen.IsStdin() {
			if !updateIndex || len(args) > 0 {
				checkError(fmt.Errorf("stdin not detected"))
			}
			files = nil // Allow an index-only rebuild from a terminal.
		}
		checkError(checkNameIndexOutput(config.OutFile, indexPath))

		var wg sync.WaitGroup
		var ranks map[uint32]string

		if printRank && len(files) > 0 {
			wg.Go(func() {
				if config.Verbose {
					log.Infof("parsing nodes file: %s", config.NodesFile)
				}
				ranks = getRanks(config.NodesFile)
				if config.Verbose {
					log.Infof("%d nodes parsed", len(ranks))
				}
			})
		}

		var m map[string][]uint32
		var dict dictionary.Dictionary
		var signature string
		wg.Go(func() {
			if config.Verbose {
				log.Infof("parsing names file: %s", config.NamesFile)
			}
			m = getTaxonName2Taxids(config.NamesFile, limitToSciName)
			if config.Verbose {
				log.Infof("%d names parsed", len(m))
			}
			if fuzzy || updateIndex {
				dict, signature = fuzzyNameDictionary(m, fuzzyNgram)
			}
		})

		desc := suggest.IndexDescription{
			Name:      "taxonkit",
			NGramSize: fuzzyNgram,
			Wrap:      [2]string{"$", "$"},
			Pad:       "$",
			Alphabet:  []string{"english", "$"},
		}
		var saved *loadedNameIndex
		var err error
		if fuzzy && !updateIndex {
			saved, err = readNameIndex(indexPath, config.NodesFile, desc, config.Verbose)
			if err != fs.ErrNotExist {
				checkError(err)
			}
		}
		wg.Wait()
		if updateIndex || (fuzzy && saved == nil) {
			checkError(writeNameIndex(indexPath, signature, dict, desc, config.Verbose))
			if fuzzy && len(files) > 0 {
				saved, err = readNameIndex(indexPath, config.NodesFile, desc, config.Verbose)
				checkError(err)
			}
		}
		if len(files) == 0 {
			return
		}
		var service *suggest.Service
		if fuzzy {
			service, err = saved.service(indexPath, signature, dict, desc, config.Verbose)
			checkError(err)
			if service != nil && config.Verbose {
				log.Infof("fuzzy name index ready")
			}
		}
		outfh, err := xopen.Wopen(config.OutFile)
		checkError(err)
		defer outfh.Close()

		// ----------------------------------------------------------

		type line2taxids struct {
			line   string
			taxids []uint32
		}

		fn := func(line string) (interface{}, bool, error) {
			line = strings.Trim(line, "\r\n ")
			if line == "" {
				return nil, false, nil
			}
			data := strings.Split(line, "\t")
			name := data[min(field, len(data)-1)]
			var taxids []uint32
			if !fuzzy {
				taxids = m[strings.ToLower(name)]
			} else if service != nil {
				searchConf, err := suggest.NewSearchConfig(name, fuzzyTopN, _metric, fuzzySimi)
				checkError(err)
				result, err := service.Suggest("taxonkit", searchConf)
				checkError(err)
				taxids = make([]uint32, 0, 8)
				for _, item := range result {
					taxids = append(taxids, m[strings.ToLower(item.Value)]...)
				}
			}

			return line2taxids{line, taxids}, true, nil
		}

		var taxid uint32
		for _, file := range files {
			reader, err := breader.NewBufferedReader(file, config.Threads, 10, fn)
			checkError(err)

			var l2t line2taxids
			var data interface{}
			for chunk := range reader.Ch {
				checkError(chunk.Err)

				for _, data = range chunk.Data {
					l2t = data.(line2taxids)
					if len(l2t.taxids) == 0 {
						if printRank {
							fmt.Fprintf(outfh, "%s\t%s\t%s\n", l2t.line, "", "")
						} else {
							fmt.Fprintf(outfh, "%s\t%s\n", l2t.line, "")
						}
						if config.LineBuffered {
							outfh.Flush()
						}

						continue
					}

					if len(l2t.taxids) > 1 {
						log.Warningf("multiple TaxIds found for '%s'", l2t.line)
					}
					for _, taxid = range l2t.taxids {
						if printRank {
							fmt.Fprintf(outfh, "%s\t%d\t%s\n", l2t.line, taxid, ranks[taxid])
						} else {
							fmt.Fprintf(outfh, "%s\t%d\n", l2t.line, taxid)
						}
						if config.LineBuffered {
							outfh.Flush()
						}
					}
				}
			}
		}
	},
}

func init() {
	RootCmd.AddCommand(name2taxidCmd)
	name2taxidCmd.Flags().BoolP("show-rank", "r", false, `show rank`)
	name2taxidCmd.Flags().IntP("name-field", "i", 1, "field index of name. data should be tab-separated")
	name2taxidCmd.Flags().BoolP("sci-name", "s", false, "only searching scientific names")

	name2taxidCmd.Flags().BoolP("update-index", "I", false, "create or replace the fuzzy name index in --data-dir before processing input")
	name2taxidCmd.Flags().BoolP("fuzzy", "f", false, "allow fuzzy match")
	name2taxidCmd.Flags().IntP("fuzzy-top-n", "n", 5, "choose the top n matches in fuzzy search")
	name2taxidCmd.Flags().IntP("fuzzy-ngram", "N", 5, "n-gram size (2-8). Taxon names are segmented into substrings of length N characters to compute similarity.")
	name2taxidCmd.Flags().StringP("fuzzy-metric", "m", "overlap", `similarity metric, available values: cosine, dice, exact, jaccard, overlap`)
	name2taxidCmd.Flags().Float64P("fuzzy-simi", "t", 0.8, "similarity threshold")
}
