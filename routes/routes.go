/*
 * Copyright (C) 2021-2024 Seraphim R. Pardee
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package routes

import (
	"bytes"
	"fmt"
	"log"
	"maps"
	"math/rand/v2"
	"slices"

	"strings"

	"github.com/alecthomas/chroma/v2/quick"
	"github.com/dgraph-io/badger/v4"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/session"
	"github.com/google/uuid"
	"github.com/mileusna/useragent"
	"github.com/mingrammer/cfmt"
	"github.com/spf13/viper"
)

var store *session.Store

func SetupRoutes(app *fiber.App, db *badger.DB) {
	store = session.New()

	setupAdminRoutes(app, db)

	app.Post("/", func(c *fiber.Ctx) error {
		apiToken := c.Get("X-API-Token")
		if apiToken == "" {
			c.SendStatus(fiber.StatusUnauthorized)
			return c.SendString("unauthorized")
		}

		var username string
		err := db.View(func(txn *badger.Txn) error {
			item, err := txn.Get([]byte("token:" + apiToken))
			if err != nil {
				return err
			}
			val, err := item.ValueCopy(nil)
			if err != nil {
				return err
			}
			username = string(val)
			return nil
		})

		if err != nil {
			if err == badger.ErrKeyNotFound {
				c.SendStatus(fiber.StatusUnauthorized)
				return c.SendString("invalid token")
			}
			handleErr(err, "encountered an error when verifying token")
		}

		potentialId := ""
		keyUsed := true
		invalidLength := false

		for keyUsed {
			potentialId = generateId()
			err := db.View(func(txn *badger.Txn) error {
				_, err := txn.Get([]byte("content:" + potentialId))
				if err != nil && err != badger.ErrKeyNotFound {
					return err
				} else if err == badger.ErrKeyNotFound {
					keyUsed = false
				}

				return nil
			})
			handleErr(err, "encountered an error when searching for existing keys")
		}

		err = db.Update(func(txn *badger.Txn) error {
			if len(c.Body()) != 0 {
				cfmt.Infof("📝 [info] making entry at %s\n", potentialId)
				err := txn.Set([]byte("content:"+potentialId), c.Body())
				if err != nil {
					return err
				}

				err = txn.Set([]byte("metadata:"+potentialId), []byte(username))
				if err != nil {
					return err
				}

				err = txn.Set([]byte("user_content:"+username+":"+potentialId), []byte{})
				return err
			} else {
				invalidLength = true
				return nil
			}
		})
		handleErr(err, "encountered an error when adding an entry to the db")

		if invalidLength {
			c.SendStatus(400)
			return c.SendString("cannot make an empty entry")
		}

		cfmt.Infof("📝 [info] entry submitted at %s\n", potentialId)

		return c.SendString(fmt.Sprintln(potentialId))
	})

	app.Get("/:id?", func(c *fiber.Ctx) error {
		id := c.Params("id")
		idNotFound := id == ""

		if !idNotFound {
			var itemValue []byte

			err := db.View(func(txn *badger.Txn) error {
				item, err := txn.Get([]byte("content:" + id))
				if err != nil && err != badger.ErrKeyNotFound {
					return err
				} else if err == badger.ErrKeyNotFound {
					idNotFound = true
					return nil
				}

				itemValue, err = item.ValueCopy(nil)
				return err
			})
			handleErr(err, fmt.Sprintf("unable to fetch %s from db", id))

			if idNotFound {
				c.SendStatus(404)
				return c.SendString("did not receive valid parameter")
			}

			ua := useragent.Parse(string(c.Context().UserAgent()))
			if ua.IsUnknown() {
				return c.SendString(string(itemValue))
			}

			queries := c.Queries()
			if len(queries) == 1 {
				lang := slices.Collect(maps.Keys(queries))[0]

				var outputHtml bytes.Buffer
				err = quick.Highlight(&outputHtml, string(itemValue), lang, "html", "gruvbox")
				handleErr(err, fmt.Sprintf("unable to syntax highlight %s\n", id))

				cfmt.Infof("👀 [info] reading %s with '%s' syntax\n", id, lang)
				return c.Render("render_syntax", fiber.Map{
					"Code": outputHtml.String(),
				})
			} else {
				cfmt.Infof("👀 [info] reading %s\n", id)
				return c.Render("render", fiber.Map{
					"Code": string(itemValue),
				})
			}
		} else {
			ua := useragent.Parse(string(c.Context().UserAgent()))
			if ua.IsUnknown() {
				return c.SendString(`there was a farmer, had a dog

and bingo was his name-o

b-i-n-g-o, b-i-n-g-o, b-i-n-g-o

and bingo was his name-o

https://sr.ht/~seraphimrp/bingo`)
			}

			return c.Render("index", nil)
		}
	})

	app.Delete("/:id", func(c *fiber.Ctx) error {
		potentialId := c.Params("id")
		keyNotFound := false

		err := db.View(func(txn *badger.Txn) error {
			_, err := txn.Get([]byte("content:" + potentialId))
			if err != nil && err != badger.ErrKeyNotFound {
				return err
			} else if err == badger.ErrKeyNotFound {
				keyNotFound = true
			}

			return nil
		})
		handleErr(err, "encountered an error when searching for existing keys")

		if keyNotFound {
			c.SendStatus(404)
			return c.SendString("did not receive valid parameter")
		}

		err = db.Update(func(txn *badger.Txn) error {
			cfmt.Infof("🗑️ [info] deleting entry at %s\n", potentialId)

			// Try to find if this belongs to a user to cleanup the user index
			item, err := txn.Get([]byte("metadata:" + potentialId))
			if err == nil {
				val, err := item.ValueCopy(nil)
				if err == nil {
					// We stored just the username in metadata.
					username := string(val)
					txn.Delete([]byte("user_content:" + username + ":" + potentialId))
				}
			}

			txn.Delete([]byte("metadata:" + potentialId))

			err = txn.Delete([]byte("content:" + potentialId))
			return err
		})
		handleErr(err, "encountered an error when deleting an entry in the db")

		cfmt.Infof("🗑️ [info] entry deleted at %s\n", potentialId)

		return c.SendString("success")
	})
}

func generateId() string {
	// TODO: optimize via https://stackoverflow.com/questions/22892120/how-to-generate-a-random-string-of-a-fixed-length-in-go
	id := ""
	characters := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

	for i := 0; i < 6; i++ {
		n := rand.IntN(len(characters))
		id = id + string(characters[n])
	}

	return id
}

func handleErr(err error, msg string) {
	if err != nil {
		cfmt.Errorf("😵 [err] %s\n", msg)
		log.Fatal(err)
	}
}

func setupAdminRoutes(app *fiber.App, db *badger.DB) {
	admin := app.Group("/admin")

	admin.Get("/login", func(c *fiber.Ctx) error {
		sess, err := store.Get(c)
		if err != nil {
			return err
		}
		if sess.Get("authenticated") == true {
			return c.Redirect("/admin")
		}

		// If there is no master token set in the config, login is not available
		if viper.GetString("master_token") == "" {
			return c.SendString("Admin panel is disabled because no master_token is configured.")
		}

		return c.Render("admin/login", nil, "")
	})

	admin.Post("/login", func(c *fiber.Ctx) error {
		sess, err := store.Get(c)
		if err != nil {
			return err
		}

		masterToken := viper.GetString("master_token")
		if masterToken == "" || c.FormValue("token") != masterToken {
			return c.Render("admin/login", fiber.Map{"Error": "Invalid token"}, "")
		}

		sess.Set("authenticated", true)
		if err := sess.Save(); err != nil {
			return err
		}

		return c.Redirect("/admin")
	})

	admin.Post("/logout", func(c *fiber.Ctx) error {
		sess, err := store.Get(c)
		if err != nil {
			return err
		}
		sess.Destroy()
		return c.Redirect("/admin/login")
	})

	// Middleware to protect subsequent admin routes
	admin.Use(func(c *fiber.Ctx) error {
		sess, err := store.Get(c)
		if err != nil {
			return err
		}

		if sess.Get("authenticated") != true {
			return c.Redirect("/admin/login")
		}

		return c.Next()
	})

	admin.Get("/", func(c *fiber.Ctx) error {
		var users []string
		err := db.View(func(txn *badger.Txn) error {
			opts := badger.DefaultIteratorOptions
			opts.PrefetchValues = false
			it := txn.NewIterator(opts)
			defer it.Close()
			prefix := []byte("user:")
			for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
				key := string(it.Item().Key())
				username := strings.TrimPrefix(key, "user:")
				users = append(users, username)
			}
			return nil
		})

		if err != nil {
			return err
		}

		return c.Render("admin/dashboard", fiber.Map{"Users": users}, "")
	})

	admin.Post("/users", func(c *fiber.Ctx) error {
		username := c.FormValue("username")
		if username == "" {
			return c.Redirect("/admin")
		}

		token := uuid.New().String()

		err := db.Update(func(txn *badger.Txn) error {
			// Save user and token
			if err := txn.Set([]byte("user:"+username), []byte(token)); err != nil {
				return err
			}
			return txn.Set([]byte("token:"+token), []byte(username))
		})

		if err != nil {
			return err
		}

		return c.Redirect("/admin/users/" + username)
	})

	admin.Get("/users/:username", func(c *fiber.Ctx) error {
		username := c.Params("username")
		var token string
		var contentIDs []string

		err := db.View(func(txn *badger.Txn) error {
			item, err := txn.Get([]byte("user:" + username))
			if err != nil {
				return err
			}
			val, err := item.ValueCopy(nil)
			if err != nil {
				return err
			}
			token = string(val)

			opts := badger.DefaultIteratorOptions
			opts.PrefetchValues = false
			it := txn.NewIterator(opts)
			defer it.Close()
			prefix := []byte("user_content:" + username + ":")
			for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
				key := string(it.Item().Key())
				id := strings.TrimPrefix(key, "user_content:"+username+":")
				contentIDs = append(contentIDs, id)
			}
			return nil
		})

		if err != nil {
			if err == badger.ErrKeyNotFound {
				return c.Status(404).SendString("User not found")
			}
			return err
		}

		return c.Render("admin/user", fiber.Map{
			"Username":   username,
			"Token":      token,
			"ContentIDs": contentIDs,
		}, "")
	})

	admin.Post("/users/:username/delete", func(c *fiber.Ctx) error {
		username := c.Params("username")
		err := db.Update(func(txn *badger.Txn) error {
			item, err := txn.Get([]byte("user:" + username))
			if err == nil {
				val, err := item.ValueCopy(nil)
				if err == nil {
					txn.Delete([]byte("token:" + string(val)))
				}
			}

			// Clean up user and all associated contents
			txn.Delete([]byte("user:" + username))

			// Delete associated content
			opts := badger.DefaultIteratorOptions
			opts.PrefetchValues = false
			it := txn.NewIterator(opts)
			defer it.Close()
			prefix := []byte("user_content:" + username + ":")
			for it.Seek(prefix); it.ValidForPrefix(prefix); it.Next() {
				key := string(it.Item().Key())
				id := strings.TrimPrefix(key, "user_content:"+username+":")

				txn.Delete([]byte("content:" + id))
				txn.Delete([]byte("metadata:" + id))
				txn.Delete([]byte(key))
			}

			return nil
		})

		if err != nil {
			return err
		}

		return c.Redirect("/admin")
	})
}
