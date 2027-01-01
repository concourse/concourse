package volume_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing/iotest"

	"github.com/concourse/concourse/v8/go-archive/tgzfs"

	"github.com/concourse/concourse/v8/tracing"
	"github.com/concourse/concourse/v8/worker/baggageclaim"
	"github.com/concourse/concourse/v8/worker/baggageclaim/internal/mtlstest"
	"github.com/concourse/concourse/v8/worker/baggageclaim/uidgid/uidgidfakes"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume"
	"github.com/concourse/concourse/v8/worker/baggageclaim/volume/volumefakes"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

var _ = Describe("Repository", func() {
	var (
		fakeFilesystem             *volumefakes.FakeFilesystem
		fakeLocker                 *volumefakes.FakeLockManager
		fakePrivilegedNamespacer   *uidgidfakes.FakeNamespacer
		fakeUnprivilegedNamespacer *uidgidfakes.FakeNamespacer

		workers    *mtlstest.Workers
		repository volume.Repository
	)

	BeforeEach(func() {
		fakeFilesystem = new(volumefakes.FakeFilesystem)
		fakeLocker = new(volumefakes.FakeLockManager)
		fakePrivilegedNamespacer = new(uidgidfakes.FakeNamespacer)
		fakeUnprivilegedNamespacer = new(uidgidfakes.FakeNamespacer)

		workers = mtlstest.New()
		repository = volume.NewRepository(
			fakeFilesystem,
			fakeLocker,
			fakePrivilegedNamespacer,
			fakeUnprivilegedNamespacer,
			false,
			workers.Transport,
		)
	})

	Describe("CreateVolume", func() {
		var (
			fakeStrategy *volumefakes.FakeStrategy
			opts         volume.VolumeOpts

			createdVolume volume.Volume
			createErr     error
		)

		BeforeEach(func() {
			fakeStrategy = new(volumefakes.FakeStrategy)
			opts = volume.VolumeOpts{
				Properties: volume.Properties{"some": "properties"},
				Privileged: false,
				Uid:        new(-1),
				Gid:        new(-1),
			}
		})

		JustBeforeEach(func() {
			createdVolume, createErr = repository.CreateVolume(
				context.Background(),
				"some-handle",
				fakeStrategy,
				opts,
			)
		})

		Context("when a new volume can be materialized with the strategy", func() {
			var fakeInitVolume *volumefakes.FakeFilesystemInitVolume

			BeforeEach(func() {
				fakeInitVolume = new(volumefakes.FakeFilesystemInitVolume)
				fakeStrategy.MaterializeReturns(fakeInitVolume, nil)
			})

			Context("when setting the properties and privileged succeeds", func() {

				BeforeEach(func() {
					fakeInitVolume.StorePropertiesReturns(nil)
					fakeInitVolume.DataPathReturns("init-data-path")
					fakeInitVolume.StorePrivilegedReturns(nil)
				})

				Context("when the volume can be initialized", func() {
					var fakeLiveVolume *volumefakes.FakeFilesystemLiveVolume

					BeforeEach(func() {
						fakeLiveVolume = new(volumefakes.FakeFilesystemLiveVolume)
						fakeLiveVolume.HandleReturns("live-handle")
						fakeLiveVolume.DataPathReturns("live-data-path")
						fakeInitVolume.InitializeReturns(fakeLiveVolume, nil)
					})

					It("succeeds", func() {
						Expect(createErr).To(BeNil())
					})

					It("returns the created volume", func() {
						Expect(createdVolume).To(Equal(volume.Volume{
							Handle:     "live-handle",
							Path:       "live-data-path",
							VolumeOpts: opts,
						}))
					})

					It("materialized with the correct volume, fs, and driver", func() {
						_, handle, fs, _ := fakeStrategy.MaterializeArgsForCall(0)
						Expect(handle).ToNot(BeEmpty())
						Expect(fs).To(Equal(fakeFilesystem))
					})

					It("does not destroy the volume (due to busted cleanup logic)", func() {
						Expect(fakeInitVolume.DestroyCallCount()).To(Equal(0))
					})

					Context("when the volume is privileged", func() {
						BeforeEach(func() {
							opts.Privileged = true
						})

						It("stores volume privileged with the right value", func() {
							Expect(fakeInitVolume.StorePrivilegedCallCount()).To(Equal(1))
							Expect(fakeInitVolume.StorePrivilegedArgsForCall(0)).To(Equal(true))
						})

						It("namespaces the data path as unprivileged before initialization", func() {
							Expect(fakeUnprivilegedNamespacer.NamespacePathCallCount()).To(Equal(0))
							Expect(fakePrivilegedNamespacer.NamespacePathCallCount()).To(Equal(1))
							_, path := fakePrivilegedNamespacer.NamespacePathArgsForCall(0)
							Expect(path).To(Equal("init-data-path"))
						})

						Context("when namespacing fails", func() {
							disaster := errors.New("nope")

							BeforeEach(func() {
								fakePrivilegedNamespacer.NamespacePathReturns(disaster)
							})

							It("returns the error", func() {
								Expect(createErr).To(Equal(disaster))
							})

							It("destroys the initializing volume", func() {
								Expect(fakeInitVolume.DestroyCallCount()).To(Equal(1))
							})
						})
					})

					Context("when the volume is not privileged", func() {
						BeforeEach(func() {
							opts.Privileged = false
						})

						It("stores volume privileged with the right value", func() {
							Expect(fakeInitVolume.StorePrivilegedCallCount()).To(Equal(1))
							Expect(fakeInitVolume.StorePrivilegedArgsForCall(0)).To(Equal(false))
						})

						It("namespaces the data path as unprivileged before initialization", func() {
							Expect(fakePrivilegedNamespacer.NamespacePathCallCount()).To(Equal(0))
							Expect(fakeUnprivilegedNamespacer.NamespacePathCallCount()).To(Equal(1))
							_, path := fakeUnprivilegedNamespacer.NamespacePathArgsForCall(0)
							Expect(path).To(Equal("init-data-path"))
						})

						Context("when namespacing fails", func() {
							disaster := errors.New("nope")

							BeforeEach(func() {
								fakeUnprivilegedNamespacer.NamespacePathReturns(disaster)
							})

							It("returns the error", func() {
								Expect(createErr).To(Equal(disaster))
							})

							It("destroys the initializing volume", func() {
								Expect(fakeInitVolume.DestroyCallCount()).To(Equal(1))
							})
						})
					})

					Context("when uid and gid are set to specific values", func() {
						BeforeEach(func() {
							opts.Uid = new(1234)
							opts.Gid = new(5678)
						})

						Context("when the volume is unprivileged", func() {
							BeforeEach(func() {
								opts.Privileged = false
							})

							It("namespaces the data path to the requested user via the unprivileged namespacer", func() {
								Expect(fakeUnprivilegedNamespacer.NamespacePathCallCount()).To(Equal(0))
								Expect(fakePrivilegedNamespacer.NamespacePathToUserCallCount()).To(Equal(0))
								Expect(fakeUnprivilegedNamespacer.NamespacePathToUserCallCount()).To(Equal(1))

								_, path, uid, gid := fakeUnprivilegedNamespacer.NamespacePathToUserArgsForCall(0)
								Expect(path).To(Equal("init-data-path"))
								Expect(uid).To(Equal(1234))
								Expect(gid).To(Equal(5678))
							})

							Context("when namespacing fails", func() {
								disaster := errors.New("nope")

								BeforeEach(func() {
									fakeUnprivilegedNamespacer.NamespacePathToUserReturns(disaster)
								})

								It("returns the error", func() {
									Expect(createErr).To(Equal(disaster))
								})

								It("destroys the initializing volume", func() {
									Expect(fakeInitVolume.DestroyCallCount()).To(Equal(1))
								})
							})
						})

						Context("when the volume is privileged", func() {
							BeforeEach(func() {
								opts.Privileged = true
							})

							It("namespaces the data path to the requested user via the privileged namespacer", func() {
								Expect(fakePrivilegedNamespacer.NamespacePathCallCount()).To(Equal(0))
								Expect(fakeUnprivilegedNamespacer.NamespacePathToUserCallCount()).To(Equal(0))
								Expect(fakePrivilegedNamespacer.NamespacePathToUserCallCount()).To(Equal(1))

								_, path, uid, gid := fakePrivilegedNamespacer.NamespacePathToUserArgsForCall(0)
								Expect(path).To(Equal("init-data-path"))
								Expect(uid).To(Equal(1234))
								Expect(gid).To(Equal(5678))
							})
						})
					})
				})

				Context("when the volume cannot be initialized", func() {
					disaster := errors.New("nope")

					BeforeEach(func() {
						fakeInitVolume.InitializeReturns(nil, disaster)
					})

					It("cleans up the volume", func() {
						Expect(fakeInitVolume.DestroyCallCount()).To(Equal(1))
					})

					It("returns the error", func() {
						Expect(createErr).To(Equal(disaster))
					})
				})
			})

			Context("when storing the properties fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeInitVolume.StorePropertiesReturns(disaster)
				})

				It("cleans up the volume", func() {
					Expect(fakeInitVolume.DestroyCallCount()).To(Equal(1))
				})

				It("does not initialize the volume", func() {
					Expect(fakeInitVolume.InitializeCallCount()).To(Equal(0))
				})

				It("returns the error", func() {
					Expect(createErr).To(Equal(disaster))
				})
			})

			Context("when storing the privileged fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeInitVolume.StorePrivilegedReturns(disaster)
				})

				It("cleans up the volume", func() {
					Expect(fakeInitVolume.DestroyCallCount()).To(Equal(1))
				})

				It("does not initialize the volume", func() {
					Expect(fakeInitVolume.InitializeCallCount()).To(Equal(0))
				})

				It("returns the error", func() {
					Expect(createErr).To(Equal(disaster))
				})
			})
		})

		Context("when creating the volume fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeStrategy.MaterializeReturns(nil, disaster)
			})

			It("returns the error", func() {
				Expect(createErr).To(Equal(disaster))
			})
		})
	})

	Describe("DestroyVolume", func() {
		var destroyErr error

		JustBeforeEach(func() {
			destroyErr = repository.DestroyVolume(context.Background(), "some-volume")
		})

		Context("when the volume can be found", func() {
			var fakeVolume *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			Context("when destroying the volume succeeds", func() {
				BeforeEach(func() {
					fakeVolume.DestroyReturns(nil)
				})

				It("returns nil", func() {
					Expect(destroyErr).To(BeNil())
				})

				It("looked up using the correct handle", func() {
					handle := fakeFilesystem.LookupVolumeArgsForCall(0)
					Expect(handle).To(Equal("some-volume"))
				})
			})

			Context("when destroying the volume fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeVolume.DestroyReturns(disaster)
				})

				It("returns the error", func() {
					Expect(destroyErr).To(Equal(disaster))
				})
			})
		})

		Context("when looking up the volume fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, disaster)
			})

			It("returns the error", func() {
				Expect(destroyErr).To(Equal(disaster))
			})
		})

		Context("when the volume can not be found", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})

			It("returns ErrVolumeDoesNotExist", func() {
				Expect(destroyErr).To(Equal(volume.ErrVolumeDoesNotExist))
			})
		})
	})

	Describe("DestroyVolumeAndDescendants", func() {
		var destroyErr error

		JustBeforeEach(func() {
			destroyErr = repository.DestroyVolumeAndDescendants(context.Background(), "parent")
		})

		Context("when the volume and its children can be found", func() {
			var (
				fakeParent     *volumefakes.FakeFilesystemLiveVolume
				fakeChild      *volumefakes.FakeFilesystemLiveVolume
				fakeSibling    *volumefakes.FakeFilesystemLiveVolume
				fakeGrandchild *volumefakes.FakeFilesystemLiveVolume
				fakeRoommate   *volumefakes.FakeFilesystemLiveVolume
			)

			BeforeEach(func() {
				fakeParent = new(volumefakes.FakeFilesystemLiveVolume)
				fakeChild = new(volumefakes.FakeFilesystemLiveVolume)
				fakeSibling = new(volumefakes.FakeFilesystemLiveVolume)
				fakeGrandchild = new(volumefakes.FakeFilesystemLiveVolume)
				fakeRoommate = new(volumefakes.FakeFilesystemLiveVolume)

				fakeParent.HandleReturns("parent")
				fakeChild.HandleReturns("child")
				fakeSibling.HandleReturns("sibling")
				fakeGrandchild.HandleReturns("grandchild")
				fakeRoommate.HandleReturns("unrelated")

				fakeChild.ParentReturns(fakeParent, true, nil)
				fakeSibling.ParentReturns(fakeParent, true, nil)
				fakeGrandchild.ParentReturns(fakeChild, true, nil)

				fakeFilesystem.ListVolumesReturns([]volume.FilesystemLiveVolume{
					fakeParent,
					fakeChild,
					fakeSibling,
					fakeGrandchild,
					fakeRoommate,
				}, nil)
				fakeFilesystem.LookupVolumeStub = func(handle string) (volume.FilesystemLiveVolume, bool, error) {
					if handle == "child" {
						return fakeChild, true, nil
					}
					if handle == "parent" {
						return fakeParent, true, nil
					}
					if handle == "grandchild" {
						return fakeGrandchild, true, nil
					}
					if handle == "sibling" {
						return fakeSibling, true, nil
					}
					if handle == "unrelated" {
						return fakeRoommate, true, nil
					}
					return nil, false, nil
				}
			})

			It("wipes out the whole family", func() {
				Expect(fakeParent.DestroyCallCount()).To(Equal(1))
				Expect(fakeChild.DestroyCallCount()).To(Equal(1))
				Expect(fakeSibling.DestroyCallCount()).To(Equal(1))
				Expect(fakeGrandchild.DestroyCallCount()).To(Equal(1))
				Expect(fakeRoommate.DestroyCallCount()).To(Equal(0))
			})
		})

		Context("when looking up the volume fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.ListVolumesReturns(nil, disaster)
			})

			It("returns the error", func() {
				Expect(destroyErr).To(Equal(disaster))
			})
		})

		Context("when the volume can not be found", func() {
			BeforeEach(func() {
				fakeFilesystem.ListVolumesReturns([]volume.FilesystemLiveVolume{}, nil)
			})

			It("returns ErrVolumeDoesNotExist and does not recurse", func() {
				Expect(destroyErr).To(Equal(volume.ErrVolumeDoesNotExist))
				Expect(fakeFilesystem.ListVolumesCallCount()).To(Equal(1))
			})
		})
	})

	Describe("ListVolumes", func() {
		var (
			queryProperties volume.Properties

			volumes volume.Volumes
			listErr error
		)

		BeforeEach(func() {
			queryProperties = volume.Properties{}
		})

		JustBeforeEach(func() {
			volumes, listErr = repository.ListVolumes(context.Background(), queryProperties)
		})

		Context("when volumes are found in the filesystem", func() {
			var fakeVolume1 *volumefakes.FakeFilesystemLiveVolume
			var fakeVolume2 *volumefakes.FakeFilesystemLiveVolume
			var fakeVolume3 *volumefakes.FakeFilesystemLiveVolume
			var fakeVolume4 *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume1 = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume1.HandleReturns("handle-1")
				fakeVolume1.DataPathReturns("handle-1-data-path")
				fakeVolume1.LoadPropertiesReturns(volume.Properties{"a": "a", "b": "b"}, nil)
				fakeVolume1.LoadPrivilegedReturns(true, nil)

				fakeVolume2 = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume2.HandleReturns("handle-2")
				fakeVolume2.DataPathReturns("handle-2-data-path")
				fakeVolume2.LoadPropertiesReturns(volume.Properties{"a": "a"}, nil)
				fakeVolume2.LoadPrivilegedReturns(false, nil)

				fakeVolume3 = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume3.HandleReturns("handle-3")
				fakeVolume3.DataPathReturns("handle-3-data-path")
				fakeVolume3.LoadPropertiesReturns(volume.Properties{"b": "b"}, nil)
				fakeVolume3.LoadPrivilegedReturns(true, nil)

				fakeVolume4 = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume4.HandleReturns("handle-4")
				fakeVolume4.DataPathReturns("handle-4-data-path")
				fakeVolume4.LoadPropertiesReturns(volume.Properties{}, nil)
				fakeVolume4.LoadPrivilegedReturns(false, nil)

				fakeFilesystem.ListVolumesReturns([]volume.FilesystemLiveVolume{
					fakeVolume1,
					fakeVolume2,
					fakeVolume3,
					fakeVolume4,
				}, nil)
			})

			Context("when no properties are given", func() {
				BeforeEach(func() {
					queryProperties = volume.Properties{}
				})

				It("succeeds", func() {
					Expect(listErr).ToNot(HaveOccurred())
				})

				It("returns all volumes", func() {
					Expect(volumes).To(Equal(volume.Volumes{
						{
							Handle:     "handle-1",
							Path:       "handle-1-data-path",
							Properties: volume.Properties{"a": "a", "b": "b"},
							Privileged: true,
						},
						{
							Handle:     "handle-2",
							Path:       "handle-2-data-path",
							Properties: volume.Properties{"a": "a"},
							Privileged: false,
						},
						{
							Handle:     "handle-3",
							Path:       "handle-3-data-path",
							Properties: volume.Properties{"b": "b"},
							Privileged: true,
						},
						{
							Handle:     "handle-4",
							Path:       "handle-4-data-path",
							Properties: volume.Properties{},
							Privileged: false,
						},
					}))
				})

				Context("when hydrating one of the volumes fails", func() {
					Context("with ErrVolumeDoesNotExist", func() {
						BeforeEach(func() {
							fakeVolume2.LoadPropertiesReturns(nil, volume.ErrVolumeDoesNotExist)
						})

						It("is not included in the response", func() {
							Expect(volumes).To(Equal(volume.Volumes{
								{
									Handle:     "handle-1",
									Path:       "handle-1-data-path",
									Properties: volume.Properties{"a": "a", "b": "b"},
									Privileged: true,
								},
								{
									Handle:     "handle-3",
									Path:       "handle-3-data-path",
									Properties: volume.Properties{"b": "b"},
									Privileged: true,
								},
								{
									Handle:     "handle-4",
									Path:       "handle-4-data-path",
									Properties: volume.Properties{},
									Privileged: false,
								},
							}))
						})
					})

					Context("with any other error", func() {
						BeforeEach(func() {
							fakeVolume2.LoadPropertiesReturns(nil, errors.New("nope"))
						})

						It("returns only working volumes", func() {
							Expect(volumes).To(Equal(volume.Volumes{
								{
									Handle:     "handle-1",
									Path:       "handle-1-data-path",
									Properties: volume.Properties{"a": "a", "b": "b"},
									Privileged: true,
								},
								{
									Handle:     "handle-3",
									Path:       "handle-3-data-path",
									Properties: volume.Properties{"b": "b"},
									Privileged: true,
								},
								{
									Handle:     "handle-4",
									Path:       "handle-4-data-path",
									Properties: volume.Properties{},
									Privileged: false,
								},
							}))
						})
					})
				})
			})

			Context("when properties are given", func() {
				BeforeEach(func() {
					queryProperties = volume.Properties{"a": "a"}
				})

				It("returns only volumes whose properties match", func() {
					Expect(volumes).To(Equal(volume.Volumes{
						{
							Handle:     "handle-1",
							Path:       "handle-1-data-path",
							Properties: volume.Properties{"a": "a", "b": "b"},
							Privileged: true,
						},
						{
							Handle:     "handle-2",
							Path:       "handle-2-data-path",
							Properties: volume.Properties{"a": "a"},
							Privileged: false,
						},
					}))
				})

				Context("when hydrating one of the volumes fails", func() {
					Context("with ErrVolumeDoesNotExist", func() {
						BeforeEach(func() {
							fakeVolume2.LoadPropertiesReturns(nil, volume.ErrVolumeDoesNotExist)
						})

						It("is not included in the response", func() {
							Expect(volumes).To(Equal(volume.Volumes{
								{
									Handle:     "handle-1",
									Path:       "handle-1-data-path",
									Properties: volume.Properties{"a": "a", "b": "b"},
									Privileged: true,
								},
							}))
						})
					})

					Context("with any other error", func() {
						BeforeEach(func() {
							fakeVolume2.LoadPropertiesReturns(nil, errors.New("nope"))
						})

						It("returns only working volumes", func() {
							Expect(volumes).To(Equal(volume.Volumes{
								{
									Handle:     "handle-1",
									Path:       "handle-1-data-path",
									Properties: volume.Properties{"a": "a", "b": "b"},
									Privileged: true,
								},
							}))
						})
					})
				})
			})
		})

		Context("when listing the volumes on the filesystem fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.ListVolumesReturns(nil, disaster)
			})

			It("returns the error", func() {
				Expect(listErr).To(Equal(disaster))
			})
		})
	})

	Describe("GetVolume", func() {
		var (
			foundVolume volume.Volume
			found       bool
			getErr      error
		)

		JustBeforeEach(func() {
			foundVolume, found, getErr = repository.GetVolume(context.Background(), "some-volume")
		})

		Context("when the volume is found in the filesystem", func() {
			var fakeVolume *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume.HandleReturns("some-volume")
				fakeVolume.DataPathReturns("some-data-path")
				fakeVolume.LoadPropertiesReturns(volume.Properties{"a": "a", "b": "b"}, nil)
				fakeVolume.LoadPrivilegedReturns(true, nil)

				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			It("succeeds", func() {
				Expect(getErr).ToNot(HaveOccurred())
			})

			It("found it by looking for the right handle", func() {
				handle := fakeFilesystem.LookupVolumeArgsForCall(0)
				Expect(handle).To(Equal("some-volume"))
			})

			It("returns the volume and true", func() {
				Expect(found).To(BeTrue())
				Expect(foundVolume).To(Equal(volume.Volume{
					Handle:     "some-volume",
					Path:       "some-data-path",
					Properties: volume.Properties{"a": "a", "b": "b"},
					Privileged: true,
				}))
			})

			Context("when hydrating one the volume fails", func() {
				Context("with ErrVolumeDoesNotExist", func() {
					BeforeEach(func() {
						fakeVolume.LoadPropertiesReturns(nil, volume.ErrVolumeDoesNotExist)
					})

					It("succeeds", func() {
						Expect(getErr).ToNot(HaveOccurred())
					})

					It("returns no volume and false", func() {
						Expect(found).To(BeFalse())
						Expect(foundVolume).To(BeZero())
					})
				})

				Context("with any other error", func() {
					disaster := errors.New("nope")

					BeforeEach(func() {
						fakeVolume.LoadPropertiesReturns(nil, disaster)
					})

					It("returns the error", func() {
						Expect(getErr).To(Equal(disaster))
					})
				})
			})
		})

		Context("when the volume is not found on the filesystem", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})

			It("succeeds", func() {
				Expect(getErr).ToNot(HaveOccurred())
			})

			It("returns no volume and false", func() {
				Expect(found).To(BeFalse())
				Expect(foundVolume).To(BeZero())
			})
		})

		Context("when looking up the volume on the filesystem fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, disaster)
			})

			It("returns the error", func() {
				Expect(getErr).To(Equal(disaster))
			})
		})
	})

	Describe("SetProperty", func() {
		var (
			setErr error
		)

		JustBeforeEach(func() {
			setErr = repository.SetProperty(context.Background(), "some-volume", "some-property", "some-value")
		})

		Context("when the volume is found in the filesystem", func() {
			var fakeVolume *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume.HandleReturns("some-volume")
				fakeVolume.DataPathReturns("some-data-path")
				fakeVolume.LoadPropertiesReturns(volume.Properties{"a": "a", "b": "b"}, nil)

				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			Context("when storing the new properties succeeds", func() {
				BeforeEach(func() {
					fakeVolume.StorePropertiesReturns(nil)
				})

				It("succeeds", func() {
					Expect(setErr).ToNot(HaveOccurred())
				})

				It("found it by looking for the right handle", func() {
					handle := fakeFilesystem.LookupVolumeArgsForCall(0)
					Expect(handle).To(Equal("some-volume"))
				})

				It("stored the right properties", func() {
					newProperties := fakeVolume.StorePropertiesArgsForCall(0)
					Expect(newProperties).To(Equal(volume.Properties{
						"a":             "a",
						"b":             "b",
						"some-property": "some-value",
					}))
				})
			})

			Context("when storing the new properties fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeVolume.StorePropertiesReturns(disaster)
				})

				It("returns the error", func() {
					Expect(setErr).To(Equal(disaster))
				})
			})

			Context("when hydrating the volume fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeVolume.LoadPropertiesReturns(nil, disaster)
				})

				It("returns the error", func() {
					Expect(setErr).To(Equal(disaster))
				})
			})
		})

		Context("when the volume is not found on the filesystem", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})

			It("returns ErrVolumeDoesNotExist", func() {
				Expect(setErr).To(Equal(volume.ErrVolumeDoesNotExist))
			})
		})

		Context("when looking up the volume on the filesystem fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, disaster)
			})

			It("returns the error", func() {
				Expect(setErr).To(Equal(disaster))
			})
		})
	})

	Describe("GetPrivileged", func() {
		var (
			getErr error
		)

		JustBeforeEach(func() {
			_, getErr = repository.GetPrivileged(context.Background(), "some-volume")
		})

		Context("when the volume is found in the filesystem", func() {
			var fakeVolume *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume.HandleReturns("some-volume")
				fakeVolume.DataPathReturns("some-data-path")

				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			Context("when getting privileged succeeds", func() {
				BeforeEach(func() {
					fakeVolume.LoadPrivilegedReturns(true, nil)
				})

				It("succeeds", func() {
					Expect(getErr).ToNot(HaveOccurred())
				})
			})

			Context("when getting privileged fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeVolume.LoadPrivilegedReturns(false, disaster)
				})

				It("returns the error", func() {
					Expect(getErr).To(Equal(disaster))
				})
			})
		})

		Context("when the volume is not found on the filesystem", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})

			It("returns ErrVolumeDoesNotExist", func() {
				Expect(getErr).To(Equal(volume.ErrVolumeDoesNotExist))
			})
		})

		Context("when looking up the volume on the filesystem fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, disaster)
			})

			It("returns the error", func() {
				Expect(getErr).To(Equal(disaster))
			})
		})
	})

	Describe("SetPrivileged", func() {
		var (
			setErr error
		)

		JustBeforeEach(func() {
			setErr = repository.SetPrivileged(context.Background(), "some-volume", true)
		})

		Context("when the volume is found in the filesystem", func() {
			var fakeVolume *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume.HandleReturns("some-volume")
				fakeVolume.DataPathReturns("some-data-path")

				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			Context("when setting privileged succeeds", func() {
				BeforeEach(func() {
					fakeVolume.StorePrivilegedReturns(nil)
				})

				It("succeeds", func() {
					Expect(setErr).ToNot(HaveOccurred())
				})
			})

			Context("when setting privileged fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeVolume.StorePrivilegedReturns(disaster)
				})

				It("returns the error", func() {
					Expect(setErr).To(Equal(disaster))
				})
			})
		})

		Context("when the volume is not found on the filesystem", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})

			It("returns ErrVolumeDoesNotExist", func() {
				Expect(setErr).To(Equal(volume.ErrVolumeDoesNotExist))
			})
		})

		Context("when looking up the volume on the filesystem fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, disaster)
			})

			It("returns the error", func() {
				Expect(setErr).To(Equal(disaster))
			})
		})
	})

	Describe("VolumeParent", func() {
		var (
			parent    volume.Volume
			found     bool
			parentErr error
		)

		JustBeforeEach(func() {
			parent, found, parentErr = repository.VolumeParent(context.Background(), "some-volume")
		})

		Context("when the volume is found in the filesystem", func() {
			var fakeVolume *volumefakes.FakeFilesystemLiveVolume

			BeforeEach(func() {
				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume.HandleReturns("some-volume")
				fakeVolume.DataPathReturns("some-data-path")
				fakeVolume.LoadPropertiesReturns(volume.Properties{"a": "a", "b": "b"}, nil)
				fakeVolume.LoadPrivilegedReturns(false, nil)

				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			Context("when the volume has a parent", func() {
				var parentVolume *volumefakes.FakeFilesystemLiveVolume

				BeforeEach(func() {
					parentVolume = new(volumefakes.FakeFilesystemLiveVolume)
					parentVolume.HandleReturns("parent-volume")
					parentVolume.DataPathReturns("parent-data-path")
					parentVolume.LoadPropertiesReturns(volume.Properties{"parent": "property"}, nil)
					parentVolume.LoadPrivilegedReturns(true, nil)

					fakeVolume.ParentReturns(parentVolume, true, nil)
				})

				It("succeeds", func() {
					Expect(parentErr).ToNot(HaveOccurred())
				})

				It("found the child volume by looking for the right handle", func() {
					handle := fakeFilesystem.LookupVolumeArgsForCall(0)
					Expect(handle).To(Equal("some-volume"))
				})

				It("returns the parent volume and true", func() {
					Expect(found).To(BeTrue())
					Expect(parent).To(Equal(volume.Volume{
						Handle:     "parent-volume",
						Path:       "parent-data-path",
						Properties: volume.Properties{"parent": "property"},
						Privileged: true,
					}))
				})

				Context("when hydrating the parent volume fails", func() {
					disaster := errors.New("nope")

					BeforeEach(func() {
						parentVolume.LoadPropertiesReturns(nil, disaster)
					})

					It("returns the special error", func() {
						Expect(parentErr).To(Equal(volume.ErrVolumeIsCorrupted))
					})
				})
			})

			Context("when the volume does not have a parent", func() {
				BeforeEach(func() {
					fakeVolume.ParentReturns(nil, false, nil)
				})

				It("succeeds", func() {
					Expect(parentErr).ToNot(HaveOccurred())
				})

				It("returns no volume and false", func() {
					Expect(found).To(BeFalse())
					Expect(parent).To(BeZero())
				})
			})

			Context("when getting the parent volume fails", func() {
				disaster := errors.New("nope")

				BeforeEach(func() {
					fakeVolume.ParentReturns(nil, false, disaster)
				})

				It("returns the error", func() {
					Expect(parentErr).To(Equal(disaster))
				})
			})
		})

		Context("when the volume is not found on the filesystem", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})

			It("returns ErrVolumeDoesNotExist", func() {
				Expect(parentErr).To(Equal(volume.ErrVolumeDoesNotExist))
			})
		})

		Context("when looking up the volume on the filesystem fails", func() {
			disaster := errors.New("nope")

			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, disaster)
			})

			It("returns the error", func() {
				Expect(parentErr).To(Equal(disaster))
			})
		})
	})

	Describe("StreamP2pOut", func() {
		const traceparent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

		var (
			streamedBytes      int64
			streamErr          error
			serverCalled       bool
			serverResponseCode int
			serverReadBytes    []byte
			serverTraceparent  string
			tempFilePath       string
		)

		BeforeEach(func() {
			tempFilePath = filepath.Join(GinkgoT().TempDir(), "StreamP2pOutTest")
		})

		JustBeforeEach(func() {
			serverCalled = false
			serverReadBytes = nil
			serverTraceparent = ""
			server := workers.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(serverResponseCode)
				serverCalled = true
				serverTraceparent = r.Header.Get("traceparent")

				var err error
				serverReadBytes, err = io.ReadAll(r.Body)
				Expect(err).ToNot(HaveOccurred())
			}))
			ctx := tracing.Extract(context.Background(), propagation.MapCarrier{"traceparent": traceparent})
			streamedBytes, streamErr = repository.StreamP2pOut(ctx, "some-handle", "/"+filepath.Base(tempFilePath), baggageclaim.GzipEncoding, server.URL)
		})

		Context("when lookup volume fails", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, true, errors.New("some-error"))
			})
			It("should fail", func() {
				Expect(streamErr).To(HaveOccurred())
				Expect(streamErr).To(Equal(errors.New("some-error")))
			})
			It("should not http request", func() {
				Expect(serverCalled).To(BeFalse())
			})
		})

		Context("when volume not found", func() {
			BeforeEach(func() {
				fakeFilesystem.LookupVolumeReturns(nil, false, nil)
			})
			It("should fail", func() {
				Expect(streamErr).To(HaveOccurred())
				Expect(streamErr).To(Equal(volume.ErrVolumeDoesNotExist))
			})
			It("should not http request", func() {
				Expect(serverCalled).To(BeFalse())
			})
		})

		Context("when volume found", func() {
			var (
				fakeVolume *volumefakes.FakeFilesystemLiveVolume
			)
			BeforeEach(func() {
				Expect(os.WriteFile(tempFilePath, []byte("hello-world"), 0600)).To(Succeed())

				fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
				fakeVolume.FilePathReturns(tempFilePath, nil)
				fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
			})

			Context("when load privileged fails", func() {
				BeforeEach(func() {
					fakeVolume.LoadPrivilegedReturns(false, errors.New("some-error"))
				})
				It("should fail", func() {
					Expect(streamErr).To(HaveOccurred())
					Expect(streamErr).To(Equal(errors.New("some-error")))
				})
				It("should not http request", func() {
					Expect(serverCalled).To(BeFalse())
				})
			})

			Context("when load privileged ok", func() {
				BeforeEach(func() {
					fakeVolume.LoadPrivilegedReturns(false, nil)
				})

				Context("remote returns error", func() {
					BeforeEach(func() {
						serverResponseCode = http.StatusInternalServerError
					})
					It("should fail", func() {
						Expect(streamErr).To(HaveOccurred())
						Expect(streamErr.Error()).To(ContainSubstring("p2p-stream-in 500:"))
					})
					It("should http request", func() {
						Expect(serverCalled).To(BeTrue())
					})
				})

				Context("remote returns ok", func() {
					BeforeEach(func() {
						serverResponseCode = http.StatusNoContent
					})
					It("should not fail", func() {
						Expect(streamErr).ToNot(HaveOccurred())
						Expect(fakeVolume.FilePathArgsForCall(0)).To(Equal(filepath.Base(tempFilePath)))
					})
					It("should receive the http request", func() {
						Expect(serverCalled).To(BeTrue())
					})
					It("should receive the trace context", func() {
						Expect(serverTraceparent).To(Equal(traceparent))
					})
					It("returns the bytes sent", func() {
						Expect(streamedBytes).To(Equal(int64(len(serverReadBytes))))
					})
					It("remote should receive bytes", func() {
						b := new(bytes.Buffer)
						err := tgzfs.Compress(b, filepath.Dir(tempFilePath), filepath.Base(tempFilePath))
						Expect(err).ToNot(HaveOccurred())
						Expect(len(serverReadBytes)).To(Equal(len(b.Bytes())))
						n := len(serverReadBytes)
						Expect(serverReadBytes[:n]).To(Equal(b.Bytes()[:n]))
					})

					Context("when tracing is configured", func() {
						var spanRecorder *tracetest.SpanRecorder

						BeforeEach(func() {
							spanRecorder = new(tracetest.SpanRecorder)
							tracing.ConfigureTraceProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder)))
						})

						AfterEach(func() {
							tracing.Configured = false
						})

						It("records the bytes sent on its span", func() {
							Expect(spanRecorder.Ended()).To(HaveLen(1))
							Expect(spanRecorder.Ended()[0].Attributes()).To(ContainElement(
								attribute.Int64("streamed-bytes", int64(len(serverReadBytes))),
							))
						})
					})
				})
			})
		})
	})

	Describe("StreamIn", func() {
		const (
			handle   = "some-handle"
			subPath  = "nested/destination"
			dataPath = "volume-data"
			payload  = "some tar content"
		)

		var (
			fakeVolume  *volumefakes.FakeFilesystemLiveVolume
			streamers   map[baggageclaim.Encoding]*volumefakes.FakeStreamer
			destination string
			setupErr    = errors.New("stream setup failed")
		)

		BeforeEach(func() {
			destination = filepath.Join(dataPath, "resolved-destination")
			fakeVolume = new(volumefakes.FakeFilesystemLiveVolume)
			fakeVolume.DataPathReturns(dataPath)
			fakeVolume.FilePathReturns(destination, nil)
			fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)

			streamers = map[baggageclaim.Encoding]*volumefakes.FakeStreamer{
				baggageclaim.GzipEncoding: new(volumefakes.FakeStreamer),
				baggageclaim.ZstdEncoding: new(volumefakes.FakeStreamer),
				baggageclaim.S2Encoding:   new(volumefakes.FakeStreamer),
				baggageclaim.RawEncoding:  new(volumefakes.FakeStreamer),
			}
			repository = volume.NewRepositoryWithStreamers(
				fakeFilesystem, fakeLocker,
				fakePrivilegedNamespacer, fakeUnprivilegedNamespacer,
				streamers[baggageclaim.GzipEncoding],
				streamers[baggageclaim.ZstdEncoding],
				streamers[baggageclaim.S2Encoding],
				streamers[baggageclaim.RawEncoding],
			)
		})

		DescribeTable("streams into the resolved destination",
			func(requestPath string, encoding baggageclaim.Encoding, privileged bool) {
				fakeVolume.LoadPrivilegedReturns(privileged, nil)

				badStream, err := repository.StreamIn(context.Background(), handle, requestPath, encoding, 0, bytes.NewBufferString(payload))
				Expect(err).NotTo(HaveOccurred())
				Expect(badStream).To(BeFalse())

				Expect(fakeFilesystem.LookupVolumeCallCount()).To(Equal(1))
				Expect(fakeFilesystem.LookupVolumeArgsForCall(0)).To(Equal(handle))
				Expect(fakeVolume.MkdirAllCallCount()).To(Equal(1))
				path, mode := fakeVolume.MkdirAllArgsForCall(0)
				Expect(path).To(Equal(subPath))
				Expect(mode).To(Equal(os.FileMode(0755)))
				Expect(fakeVolume.FilePathCallCount()).To(Equal(1))
				Expect(fakeVolume.FilePathArgsForCall(0)).To(Equal(subPath))
				Expect(fakeVolume.StatCallCount()).To(BeZero())

				for otherEncoding, streamer := range streamers {
					if otherEncoding != encoding {
						Expect(streamer.InCallCount()).To(BeZero())
					}
				}
				streamer := streamers[encoding]
				Expect(streamer.InCallCount()).To(Equal(1))
				reader, path, streamPrivileged := streamer.InArgsForCall(0)
				Expect(path).To(Equal(destination))
				Expect(streamPrivileged).To(Equal(privileged))
				Expect(io.ReadAll(reader)).To(Equal([]byte(payload)))

				namespacer, unusedNamespacer := fakeUnprivilegedNamespacer, fakePrivilegedNamespacer
				if privileged {
					namespacer, unusedNamespacer = fakePrivilegedNamespacer, fakeUnprivilegedNamespacer
				}
				Expect(namespacer.NamespacePathCallCount()).To(Equal(1))
				_, namespacedPath := namespacer.NamespacePathArgsForCall(0)
				Expect(namespacedPath).To(Equal(dataPath))
				Expect(unusedNamespacer.NamespacePathCallCount()).To(BeZero())
			},
			Entry("gzip", subPath, baggageclaim.GzipEncoding, false),
			Entry("gzip with a leading slash", "/"+subPath, baggageclaim.GzipEncoding, false),
			Entry("zstd with a privileged volume", subPath, baggageclaim.ZstdEncoding, true),
			Entry("s2", subPath, baggageclaim.S2Encoding, false),
			Entry("raw", subPath, baggageclaim.RawEncoding, false),
		)

		Context("when creating the destination reports it already exists", func() {
			BeforeEach(func() {
				fakeVolume.MkdirAllReturns(os.ErrExist)
			})

			AfterEach(func() {
				Expect(fakeVolume.StatCallCount()).To(Equal(1))
				Expect(fakeVolume.StatArgsForCall(0)).To(Equal(subPath))
			})

			It("uses the destination if it is a directory", func() {
				info, err := os.Stat(GinkgoT().TempDir())
				Expect(err).NotTo(HaveOccurred())
				fakeVolume.StatReturns(info, nil)

				badStream, err := repository.StreamIn(context.Background(), handle, subPath, baggageclaim.GzipEncoding, 0, bytes.NewBufferString(payload))
				Expect(err).NotTo(HaveOccurred())
				Expect(badStream).To(BeFalse())
				Expect(streamers[baggageclaim.GzipEncoding].InCallCount()).To(Equal(1))
			})

			It("rejects an existing file", func() {
				path := filepath.Join(GinkgoT().TempDir(), "file")
				Expect(os.WriteFile(path, nil, 0600)).To(Succeed())
				info, err := os.Stat(path)
				Expect(err).NotTo(HaveOccurred())
				fakeVolume.StatReturns(info, nil)

				badStream, err := repository.StreamIn(context.Background(), handle, subPath, baggageclaim.GzipEncoding, 0, bytes.NewBufferString(payload))
				Expect(err).To(MatchError(ContainSubstring("destination exists but is not a directory")))
				Expect(errors.Is(err, os.ErrExist)).To(BeTrue())
				Expect(badStream).To(BeFalse())
				Expect(fakeVolume.FilePathCallCount()).To(BeZero())
				Expect(streamers[baggageclaim.GzipEncoding].InCallCount()).To(BeZero())
			})
		})

		DescribeTable("returns setup errors before invoking a streamer",
			func(setup func(), encoding baggageclaim.Encoding, expectedErr error) {
				setup()

				badStream, err := repository.StreamIn(context.Background(), handle, subPath, encoding, 0, bytes.NewBufferString(payload))
				Expect(err).To(MatchError(expectedErr))
				Expect(badStream).To(BeFalse())
				for _, streamer := range streamers {
					Expect(streamer.InCallCount()).To(BeZero())
				}
			},
			Entry("volume lookup fails", func() { fakeFilesystem.LookupVolumeReturns(nil, false, setupErr) }, baggageclaim.GzipEncoding, setupErr),
			Entry("volume is missing", func() { fakeFilesystem.LookupVolumeReturns(nil, false, nil) }, baggageclaim.GzipEncoding, volume.ErrVolumeDoesNotExist),
			Entry("directory creation fails", func() { fakeVolume.MkdirAllReturns(setupErr) }, baggageclaim.GzipEncoding, setupErr),
			Entry("stat fails", func() {
				fakeVolume.MkdirAllReturns(os.ErrExist)
				fakeVolume.StatReturns(nil, setupErr)
			}, baggageclaim.GzipEncoding, setupErr),
			Entry("destination resolution fails", func() { fakeVolume.FilePathReturns("", setupErr) }, baggageclaim.GzipEncoding, setupErr),
			Entry("loading privileges fails", func() { fakeVolume.LoadPrivilegedReturns(false, setupErr) }, baggageclaim.GzipEncoding, setupErr),
			Entry("namespacing fails", func() { fakeUnprivilegedNamespacer.NamespacePathReturns(setupErr) }, baggageclaim.GzipEncoding, setupErr),
			Entry("encoding is unsupported", func() {}, baggageclaim.Encoding("unsupported"), volume.ErrUnsupportedStreamEncoding),
		)

		It("returns the streamer's error and bad-stream flag", func() {
			streamErr := errors.New("unpacking failed")
			streamers[baggageclaim.GzipEncoding].InReturns(true, streamErr)

			badStream, err := repository.StreamIn(context.Background(), handle, subPath, baggageclaim.GzipEncoding, 0, bytes.NewBufferString(payload))
			Expect(err).To(MatchError(streamErr))
			Expect(badStream).To(BeTrue())
		})

		It("preserves the size limit error when the streamer reports a read failure", func() {
			const limit = 4
			limitErr := volume.ErrExceedStreamLimit{Limit: limit}
			streamers[baggageclaim.GzipEncoding].InStub = func(reader io.Reader, _ string, _ bool) (bool, error) {
				data, err := io.ReadAll(reader)
				Expect(data).To(Equal([]byte(payload[:limit])))
				Expect(err).To(MatchError(limitErr))
				return true, errors.New("unpacking failed")
			}

			badStream, err := repository.StreamIn(context.Background(), handle, subPath, baggageclaim.GzipEncoding, float64(limit)/(1024*1024), bytes.NewBufferString(payload))
			Expect(err).To(MatchError(ContainSubstring("unpacking failed")))
			Expect(errors.Is(err, limitErr)).To(BeTrue())
			Expect(badStream).To(BeTrue())
		})
	})

	Describe("StreamOut tracing", func() {
		var (
			spanRecorder     *tracetest.SpanRecorder
			fakeGzipStreamer *volumefakes.FakeStreamer
			streamingRepo    volume.Repository
		)

		BeforeEach(func() {
			spanRecorder = new(tracetest.SpanRecorder)
			tracing.ConfigureTraceProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spanRecorder)))

			fakeGzipStreamer = new(volumefakes.FakeStreamer)
			fakeGzipStreamer.OutStub = func(dest io.Writer, _ string, _ bool) error {
				_, err := dest.Write([]byte("some tar content"))
				return err
			}
			streamingRepo = volume.NewRepositoryWithStreamers(
				fakeFilesystem, fakeLocker,
				fakePrivilegedNamespacer, fakeUnprivilegedNamespacer,
				fakeGzipStreamer,
				new(volumefakes.FakeStreamer),
				new(volumefakes.FakeStreamer),
				new(volumefakes.FakeStreamer),
			)

			fakeVolume := new(volumefakes.FakeFilesystemLiveVolume)
			fakeVolume.DataPathReturns(GinkgoT().TempDir())
			fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)
		})

		AfterEach(func() {
			tracing.Configured = false
		})

		It("resolves a leading-slash path within the volume", func() {
			fakeVolume := new(volumefakes.FakeFilesystemLiveVolume)
			source := filepath.Join(GinkgoT().TempDir(), "nested", "file")
			fakeVolume.FilePathReturns(source, nil)
			fakeFilesystem.LookupVolumeReturns(fakeVolume, true, nil)

			err := streamingRepo.StreamOut(context.Background(), "some-handle", "/nested/file", baggageclaim.GzipEncoding, new(bytes.Buffer))
			Expect(err).NotTo(HaveOccurred())
			Expect(fakeVolume.FilePathArgsForCall(0)).To(Equal("nested/file"))
			_, streamedSource, _ := fakeGzipStreamer.OutArgsForCall(0)
			Expect(streamedSource).To(Equal(source))
		})

		It("records the bytes written on its span", func() {
			dest := new(bytes.Buffer)
			err := streamingRepo.StreamOut(context.Background(), "some-handle", ".", baggageclaim.GzipEncoding, dest)
			Expect(err).ToNot(HaveOccurred())
			Expect(dest.String()).To(Equal("some tar content"))

			Expect(spanRecorder.Ended()).To(HaveLen(1))
			Expect(spanRecorder.Ended()[0].Attributes()).To(ContainElement(
				attribute.Int64("streamed-bytes", int64(dest.Len())),
			))
		})

		It("records the bytes written before the stream fails", func() {
			fakeGzipStreamer.OutStub = func(dest io.Writer, _ string, _ bool) error {
				_, _ = dest.Write([]byte("some tar"))
				return errors.New("tar failed")
			}

			err := streamingRepo.StreamOut(context.Background(), "some-handle", ".", baggageclaim.GzipEncoding, new(bytes.Buffer))
			Expect(err).To(MatchError("tar failed"))

			Expect(spanRecorder.Ended()).To(HaveLen(1))
			Expect(spanRecorder.Ended()[0].Attributes()).To(ContainElement(attribute.Int64("streamed-bytes", 8)))
		})
	})

	Describe("CleanupOrphanedVolumes", func() {
		var cleanupErr error

		JustBeforeEach(func() {
			cleanupErr = repository.CleanupOrphanedVolumes(context.Background())
		})

		Context("when CleanupOrphanedEntries succeeds", func() {
			BeforeEach(func() {
				fakeFilesystem.CleanupOrphanedEntriesReturns(nil)
			})

			It("delegates to filesystem.CleanupOrphanedEntries", func() {
				Expect(cleanupErr).ToNot(HaveOccurred())
				Expect(fakeFilesystem.CleanupOrphanedEntriesCallCount()).To(Equal(1))
			})
		})

		Context("when CleanupOrphanedEntries fails", func() {
			expectedErr := errors.New("cleanup-failed")

			BeforeEach(func() {
				fakeFilesystem.CleanupOrphanedEntriesReturns(expectedErr)
			})

			It("returns the error", func() {
				Expect(cleanupErr).To(Equal(expectedErr))
			})
		})
	})
})

var _ = Describe("LimitedReader", func() {
	var (
		limitReader *volume.LimitedReader
		buffer      *bytes.Buffer
		readBytes   int
		readErr     error
	)
	BeforeEach(func() {
		buffer = new(bytes.Buffer)
	})
	JustBeforeEach(func() {
		var p = make([]byte, 100)
		readBytes, readErr = limitReader.Read(p)
	})
	Context("when not hit limit", func() {
		BeforeEach(func() {
			limitReader = volume.NewLimitedReader(100, buffer)
			n, err := buffer.Write([]byte("1234567890"))
			Expect(err).ToNot(HaveOccurred())
			Expect(n).To(Equal(10))
		})
		It("should read the whole content", func() {
			Expect(readErr).ToNot(HaveOccurred())
			Expect(readBytes).To(Equal(10))
		})
	})
	Context("when the last read returns data and EOF together", func() {
		BeforeEach(func() {
			buffer.WriteString("1234567890")
			limitReader = volume.NewLimitedReader(6, iotest.DataErrReader(buffer))
		})

		It("counts the final bytes against the limit", func() {
			Expect(readBytes).To(Equal(6))
			Expect(readErr).To(MatchError(volume.ErrExceedStreamLimit{Limit: 6}))
			Expect(limitReader.LastError()).To(Equal(readErr))
		})
	})
	Context("when hit limit", func() {
		BeforeEach(func() {
			limitReader = volume.NewLimitedReader(6, buffer)
			n, err := buffer.Write([]byte("1234567890"))
			Expect(err).ToNot(HaveOccurred())
			Expect(n).To(Equal(10))
		})
		It("should read the whole content", func() {
			Expect(readErr).To(HaveOccurred())
			Expect(readErr.Error()).To(Equal("exceeded volume streaming limit of 6B"))
			Expect(readBytes).To(Equal(6))
		})
	})
})
